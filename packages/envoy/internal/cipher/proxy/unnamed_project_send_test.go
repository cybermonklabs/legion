package proxy

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// grantHeld gives unlimitedPlaceholder's grant the token, with no limit, under the name that held describes.
func grantHeld(r *rig, held requests.AirlockGrantName) {
	grantSlack(r, unlimitedPlaceholder, limitGrantID, requests.AirlockSecret{Slots: map[string]string{requests.SlotValue: slackValue}})
	held.Slots = map[string]string{requests.SlotValue: unlimitedPlaceholder}
	r.grants.setConnection(unlimitedPlaceholder, requests.AirlockConnection{
		GrantID: limitGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue, Operator: slackPerson,
		Names: map[string]requests.AirlockGrantName{slackName: held},
	})
}

// TestOnlyAProjectsCallToSlackIsCheckedAtItsSend: the check at the send is one more read of the grant, after
// the CONNECT's and the one at the start of the call. A call that no project holds, or that goes to another
// service, has none.
func TestOnlyAProjectsCallToSlackIsCheckedAtItsSend(t *testing.T) {
	asked := time.Now()
	for _, c := range []struct {
		name  string
		held  requests.AirlockGrantName
		host  string
		reads int
	}{
		{"a project's Slack token", requests.AirlockGrantName{ProjectAsked: asked, Slack: true}, boundHost, 3},
		{"a project's other secret, to Slack's API", requests.AirlockGrantName{ProjectAsked: asked}, slackAPIHost, 3},
		{"a project's other secret, to Slack's files", requests.AirlockGrantName{ProjectAsked: asked}, slackFileHost, 3},
		{"a project's other secret, to another service", requests.AirlockGrantName{ProjectAsked: asked}, boundHost, 2},
		{"a secret that no project holds, to Slack's API", requests.AirlockGrantName{}, slackAPIHost, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newServedRig(t, []string{slackAPIHost, slackFileHost}, slackRules(), Options{})
			grantHeld(r, c.held)
			post := on(c.host, jsonPost(postTo(unlisted)))
			sendSlack(t, r, r.client(unlimitedPlaceholder), unlimitedPlaceholder, post).served(t, c.name, post, slackValue)
			if reads := r.grants.connectionReads(); reads != c.reads {
				t.Errorf("the call read its grant %d times; want %d", reads, c.reads)
			}
		})
	}
}

// keptPeople is a store that takes each answer about a person. Without one the gate says that it could not keep
// the hold, and not that the person is held.
type keptPeople struct{ projectaccess.Keeper }

func (keptPeople) KeepPersonAnswer(context.Context, string, string, *bool, time.Time, *time.Time) error {
	return nil
}

func (keptPeople) PersonStanding(context.Context, string) (store.Standing, bool, error) {
	return store.Standing{}, false, nil
}

// TestAPersonWhomDispatchHoldsIsHeardAtTheSend: Dispatch holds the call's person while the proxy dials, and the
// answer from the start of the call, which held nobody, is still kept.
func TestAPersonWhomDispatchHoldsIsHeardAtTheSend(t *testing.T) {
	for _, held := range []bool{false, true} {
		stand := projectaccesstest.NewServer(t, nil, nil)
		access := projectaccess.New(stand.URL, stand.Account, nil)
		access.Keep(keptPeople{}, slog.New(slog.DiscardHandler), nil)
		gate := hold.New(hold.Config{Access: access, Log: slog.New(slog.DiscardHandler)})
		r := newRuledRig(t, slackRules(), Options{Hold: gate})
		grantHeld(r, requests.AirlockGrantName{ProjectAsked: r.proxy.clock.Now(), Slack: true})
		var once sync.Once
		r.holdDial = func(ctx context.Context) context.Context {
			once.Do(func() { stand.SetHeld(slackPerson, held) })
			return ctx
		}
		post := jsonPost(postTo(unlisted))
		answer, body := r.do(r.client(unlimitedPlaceholder), post.method, "https://"+boundHost+post.path, post.body,
			"Authorization", "Bearer "+unlimitedPlaceholder, "Content-Type", slackJSON)
		sent := len(r.requests())
		if !held {
			if answer.StatusCode != http.StatusOK || sent != 1 {
				t.Errorf("the post of a person whom Dispatch does not hold answered %d %q and Slack got %d calls; want 200 and the one", answer.StatusCode, body, sent)
			}
			continue
		}
		if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != hold.CodeHeld || answer.Header.Get(forwardedHeader) != "false" || sent != 0 {
			t.Errorf("the post of a held person answered %d %s, %s: %s, %q and Slack got %d calls; want 403 %s, false and none", answer.StatusCode, answer.Header.Get(codeHeader),
				forwardedHeader, answer.Header.Get(forwardedHeader), body, sent, hold.CodeHeld)
		}
	}
}

// countingService puts a service of its own behind host, one that speaks protocol, since the rig's keeps a call
// only once its whole body has arrived. read counts the bytes that it reads on HTTP/1.1, and calls the calls
// whose headers arrived. On HTTP/2 the connection has bytes of its own, so read stays zero there. ended gets a
// value as each HTTP/1.1 connection ends.
func countingService(t *testing.T, r *rig, host, protocol string) (read, calls *atomic.Int64, ended <-chan struct{}) {
	t.Helper()
	certificate, _, err := r.service.Authority().Leaf([]string{host})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var service net.Listener = tls.NewListener(listener, &tls.Config{
		Certificates: []tls.Certificate{*certificate}, MinVersion: tls.VersionTLS12, NextProtos: []string{protocol},
	})
	read, calls = &atomic.Int64{}, &atomic.Int64{}
	ends := make(chan struct{}, 8)
	if protocol == protocolHTTP1 {
		service = &wrapListener{Listener: service, wrap: []func(net.Conn) net.Conn{func(conn net.Conn) net.Conn {
			return &countedConn{Conn: conn, read: read, ended: ends}
		}}}
	}
	server := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, call *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, call.Body)
	})}
	go func() { _ = server.Serve(service) }()
	t.Cleanup(func() { _ = server.Close() })
	r.dialTo[net.JoinHostPort(host, "443")] = listener.Addr().String()
	return read, calls, ends
}

// TestNothingOfAProjectsCallLeavesOnceItsGrantEnds: the grant ends while the proxy dials, as it does when the
// project turns private. The next call goes, and shows that the counts work.
func TestNothingOfAProjectsCallLeavesOnceItsGrantEnds(t *testing.T) {
	for _, protocol := range []string{protocolHTTP1, protocolH2} {
		for _, c := range []struct {
			name  string
			slack bool
			host  string
		}{
			{"a Slack token", true, boundHost},
			{"another secret to Slack", false, slackAPIHost},
		} {
			t.Run(c.name+", a service that speaks "+protocol, func(t *testing.T) {
				r := newServedRig(t, []string{slackAPIHost}, slackRules(), Options{})
				read, calls, ended := countingService(t, r, c.host, protocol)
				grantHeld(r, requests.AirlockGrantName{ProjectAsked: r.proxy.clock.Now(), Slack: c.slack})
				var once sync.Once
				r.holdDial = func(ctx context.Context) context.Context {
					once.Do(func() { r.grants.endGrant(unlimitedPlaceholder, limitGrantID) })
					return ctx
				}
				// The body is longer than the buffer that net/http writes a request through, so a call that is
				// written before its check reaches the service.
				client, post := r.client(unlimitedPlaceholder), jsonPost(postTo(unlisted)+strings.Repeat(" ", 64<<10))
				send := func() (*http.Response, string) {
					return r.do(client, post.method, "https://"+c.host+post.path, post.body,
						"Authorization", "Bearer "+unlimitedPlaceholder, "Content-Type", slackJSON)
				}
				answer, body := send()
				if answer.StatusCode != http.StatusProxyAuthRequired || answer.Header.Get(codeHeader) != codeGrantNotLive || answer.Header.Get(forwardedHeader) != "false" {
					t.Fatalf("the call whose grant ended while the proxy dialled answered %d %s, %s: %s, %q; want 407 %s and false", answer.StatusCode, answer.Header.Get(codeHeader),
						forwardedHeader, answer.Header.Get(forwardedHeader), body, codeGrantNotLive)
				}
				if protocol == protocolHTTP1 {
					testwait.Receive(t, "the refused call's connection to end", ended)
					if got := read.Load(); got != 0 {
						t.Errorf("the service read %d bytes of the refused call; want none", got)
					}
				}

				r.grants.liveAgain(unlimitedPlaceholder)
				if answer, body := send(); answer.StatusCode != http.StatusOK {
					t.Fatalf("the next call answered %d %q; want 200", answer.StatusCode, body)
				}
				if got := calls.Load(); got != 1 {
					t.Errorf("the headers of %d calls arrived; want those of the second call alone", got)
				}
				if protocol == protocolHTTP1 && read.Load() == 0 {
					t.Error("the service read no byte of the call that went; want its count to see one")
				}
				// On one connection the refused call's headers would have come before the second call's.
				if dials := r.dials.Load(); protocol == protocolH2 && dials != 1 {
					t.Errorf("the proxy dialled %d times; want both calls on one connection", dials)
				}
			})
		}
	}
}

// TestALongBodyOfAProjectsCallEndsWithItsGrant: the proxy streams a body too long to hold. The grant ends after
// the start of it has left, so Slack never gets the last byte. The same call under a grant that lives arrives
// byte for byte.
func TestALongBodyOfAProjectsCallEndsWithItsGrant(t *testing.T) {
	for _, ends := range []bool{false, true} {
		r, watched, registry := newCarriedRig(t, slackRules())
		grantHeld(r, requests.AirlockGrantName{ProjectAsked: r.proxy.clock.Now(), Slack: true})
		body := `{"channel":"` + channelA + `","text":"` + strings.Repeat("x", maxSlackPostBody+1<<16) + `"}`
		c := newGrantedCall(t, r, watched, registry, unlimitedPlaceholder, http.MethodPost, "https://"+boundHost+slackPostPath, body,
			"Authorization", "Bearer "+unlimitedPlaceholder, "Content-Type", slackJSON)
		call, sendLast := c.startAllButLast(t)
		// The CONNECT, the start of the call and its send.
		testwait.Until(t, "the proxy to read the grant at the send", func() (int, bool) {
			reads := r.grants.connectionReads()
			return reads, reads == 3
		})
		if ends {
			r.grants.endGrant(unlimitedPlaceholder, limitGrantID)
		}
		sendLast()
		got := testwait.Receive(t, "the call to be answered", call.done)
		if got.err != nil {
			t.Fatalf("grant ends %v: %v", ends, got.err)
		}
		seen := r.requests()
		if !ends {
			if got.answer.StatusCode != http.StatusOK || len(seen) != 1 || seen[0].Body != body {
				t.Errorf("under a grant that lives the call answered %d and Slack got %d calls; want 200 and the one call byte for byte", got.answer.StatusCode, len(seen))
			}
			continue
		}
		if got.answer.StatusCode != http.StatusProxyAuthRequired || got.answer.Header.Get(codeHeader) != codeGrantNotLive || got.answer.Header.Get(forwardedHeader) != "unknown" {
			t.Errorf("the call answered %d %s, %s: %s; want 407 %s and unknown, as its start had left", got.answer.StatusCode, got.answer.Header.Get(codeHeader),
				forwardedHeader, got.answer.Header.Get(forwardedHeader), codeGrantNotLive)
		}
		if len(seen) != 0 {
			t.Errorf("Slack got %d whole calls; want none", len(seen))
		}
	}
}

// onOneClient has b's machine ask one Dispatch through one client, which keeps its answers as a broker's does,
// and answers both. dispatchAt.serve cannot show what a kept answer does, since it makes a new client.
func (b *slackBroker) onOneClient(t *testing.T, rows slackProjects) (*projectaccesstest.Server, *projectaccess.Client) {
	t.Helper()
	stand := projectaccesstest.NewServer(t, rows, nil)
	client := projectaccess.New(stand.URL, stand.Account, nil)
	b.machine(t).Projects = client
	return stand, client
}

// whileDialling has change run as the proxy first dials for b, after the call's grant was read.
func (b *slackBroker) whileDialling(change func()) {
	var once sync.Once
	b.holdDial = func(ctx context.Context) context.Context {
		once.Do(change)
		return ctx
	}
}

// refusedAtItsSend fails t unless b's post to host is answered status and code and nothing of it left. An empty
// code is any.
func (b *slackBroker) refusedAtItsSend(t *testing.T, host string, status int, code string) {
	t.Helper()
	post := jsonPost(postTo(unlisted))
	answer, body := b.do(b.client, post.method, "https://"+host+post.path, post.body, "Authorization", "Bearer "+b.password, "Content-Type", slackJSON)
	if answer.StatusCode != status || code != "" && answer.Header.Get(codeHeader) != code || answer.Header.Get(forwardedHeader) != "false" {
		t.Errorf("the post answered %d %s, %s: %s, %q; want %d %s and false", answer.StatusCode, answer.Header.Get(codeHeader),
			forwardedHeader, answer.Header.Get(forwardedHeader), body, status, code)
	}
	if seen := b.requests(); len(seen) != 0 {
		t.Errorf("Slack got %+v; want nothing", seen)
	}
}

// The tags of a project's Slack token, and of a project's secret that the policy does not mark as one.
var (
	projectSlackTags = map[string]string{policy.TagProject: privKey, policy.TagProjectChannels: policy.ProjectChannelsSlack}
	projectOtherTags = map[string]string{policy.TagProject: privKey}
)

// TestASlackCallHearsAProjectThatItsSessionDoesNotName: the session gets the project's secret because the
// project is public. The answer that says so is seconds old and still kept when the project turns private, so
// the check at the send must ask Dispatch again, whatever the session's login opens.
func TestASlackCallHearsAProjectThatItsSessionDoesNotName(t *testing.T) {
	t.Parallel()
	private := privateRow([]string{channelA, unlisted}, slackPerson)
	for _, login := range []struct {
		name string
		hand bool
	}{{"a hand sign-in", true}, {"a shared login", false}} {
		for _, secret := range []struct {
			name, host string
			tags       map[string]string
		}{
			{"a Slack token", boundHost, projectSlackTags},
			{"another secret to Slack", slackAPIHost, projectOtherTags},
		} {
			broker := func(t *testing.T) (*slackBroker, *projectaccesstest.Server) {
				t.Helper()
				b := newTaggedSlackBroker(t, slackName, nil, secret.tags, slackProjects{privKey: publicRow()}, []string{}...)
				stand, _ := b.onOneClient(t, slackProjects{privKey: publicRow()})
				if login.hand {
					b.machine(t).Subjects = handSignIns{}
				}
				return b, stand
			}
			t.Run(login.name+", "+secret.name+", the project turns private", func(t *testing.T) {
				b, stand := broker(t)
				b.whileDialling(func() { stand.SetRow(privKey, private) })
				b.refusedAtItsSend(t, secret.host, http.StatusProxyAuthRequired, codeGrantNotLive)
			})
			t.Run(login.name+", "+secret.name+", Dispatch stops answering", func(t *testing.T) {
				b, stand := broker(t)
				b.whileDialling(func() { stand.SetProjectsDown(true) })
				b.refusedAtItsSend(t, secret.host, http.StatusServiceUnavailable, "")
				stand.SetProjectsDown(false)
				post := on(secret.host, jsonPost(postTo(unlisted)))
				b.post(t, post).served(t, "a post once Dispatch answers that the project is public", post, slackValue)
			})
			t.Run(login.name+", "+secret.name+", the project stays public", func(t *testing.T) {
				b, stand := broker(t)
				var before atomic.Int64
				b.whileDialling(func() { before.Store(int64(stand.ProjectCalls())) })
				post := on(secret.host, jsonPost(postTo(unlisted)))
				b.post(t, post).served(t, "a post while the project is public", post, slackValue)
				if before.Load() == 0 || int64(stand.ProjectCalls()) == before.Load() {
					t.Errorf("Dispatch had %d questions about the project as the proxy dialled and %d after the post; want one asked at the send", before.Load(), stand.ProjectCalls())
				}
			})
		}
	}
}

// TestASlackCallHearsThatItsPersonTurnsRestricted: a restricted member's sessions get no secret, whatever the
// project. The answer from the start of the call says that the person is no such member and is still kept at
// the send, and it is the read of the grant that decides on it, so the person has to be asked about before that
// read.
func TestASlackCallHearsThatItsPersonTurnsRestricted(t *testing.T) {
	t.Parallel()
	for _, session := range []struct {
		name     string
		projects []string
		tags     map[string]string
	}{
		{"a session that names the project", []string{privKey}, map[string]string{policy.TagProjectChannels: policy.ProjectChannelsSlack}},
		{"a session that does not name it", []string{}, projectSlackTags},
	} {
		broker := func(t *testing.T) (*slackBroker, *projectaccesstest.Server) {
			t.Helper()
			b := newTaggedSlackBroker(t, slackName, nil, session.tags, slackProjects{privKey: publicRow()}, session.projects...)
			stand, client := b.onOneClient(t, slackProjects{privKey: publicRow()})
			b.machine(t).Subjects = handSignIns{}
			b.proxy.hold = hold.New(hold.Config{Access: client, Log: slog.New(slog.DiscardHandler)})
			return b, stand
		}
		t.Run(session.name+", the person turns restricted", func(t *testing.T) {
			b, stand := broker(t)
			b.whileDialling(func() { stand.SetMemberKind(slackPerson, projectaccess.MemberRestricted) })
			b.refusedAtItsSend(t, boundHost, http.StatusProxyAuthRequired, codeGrantNotLive)
		})
		t.Run(session.name+", nothing changes", func(t *testing.T) {
			b, _ := broker(t)
			post := jsonPost(postTo(unlisted))
			b.post(t, post).served(t, "a post of a person who stays a full member", post, slackValue)
		})
	}
}
