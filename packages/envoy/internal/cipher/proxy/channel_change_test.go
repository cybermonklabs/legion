package proxy

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// slackProjects is what Dispatch holds, by project key.
type slackProjects = map[string]projectaccesstest.Row

// publicRow is a public project of slackOwner's, whose owner named channelA.
func publicRow() projectaccesstest.Row {
	return projectaccesstest.Row{Visibility: "public", Owner: slackOwner, SlackChannels: []string{channelA}}
}

// machine is the request machine behind b's proxy. A row changes it before its first post alone.
func (b *slackBroker) machine(t *testing.T) *requests.Machine {
	t.Helper()
	m, ok := b.proxy.grants.(*requests.Machine)
	if !ok {
		t.Fatalf("the proxy reads its grants from %T; want the request machine", b.proxy.grants)
	}
	return m
}

// unanswered fails t unless a was answered 503 and reached no service.
func (a slackAnswer) unanswered(t *testing.T, what string) {
	t.Helper()
	if a.status != http.StatusServiceUnavailable || len(a.seen) != 0 {
		t.Errorf("%s answered %d %q and reached the stand-in %d time(s); want 503 and no call", what, a.status, a.body, len(a.seen))
	}
}

// TestTheNextSlackCallHearsAProjectsChange: the proxy holds the token's value for minutes. What Dispatch
// says of the session's projects holds the next call all the same, with no time passed.
func TestTheNextSlackCallHearsAProjectsChange(t *testing.T) {
	t.Parallel()
	toA, toB, toUnlisted := jsonPost(postTo(channelA)), jsonPost(postTo(channelB)), jsonPost(postTo(unlisted))
	update := slackPost{method: http.MethodPost, path: "/api/chat.update", header: [][2]string{{"Content-Type", slackJSON}}, body: postTo(channelA)}
	private := func(channels ...string) projectaccesstest.Row { return privateRow(channels, slackPerson) }
	lost := privateRow([]string{channelA}, slackInsider)
	noList := private(channelA)
	noList.OmitSlackChannels = true
	for _, c := range []struct {
		name            string
		before, after   slackProjects
		first           slackPost
		refused, served []slackPost
	}{
		{"a public project turns private", slackProjects{privKey: publicRow()}, slackProjects{privKey: private(channelA)},
			toUnlisted, []slackPost{toUnlisted, update}, []slackPost{toA}},
		{"a public project turns private and its owner named no channel", slackProjects{privKey: publicRow()}, slackProjects{privKey: private()},
			toA, []slackPost{toA}, nil},
		{"a public project turns private without the session's person", slackProjects{privKey: publicRow()}, slackProjects{privKey: lost},
			toA, []slackPost{toA, toUnlisted}, nil},
		{"a public project turns private and its answer names no channel list", slackProjects{privKey: publicRow()}, slackProjects{privKey: noList},
			toA, []slackPost{toA}, nil},
		{"the owner of a private project takes a channel off", slackProjects{privKey: private(channelA, channelB)}, slackProjects{privKey: private(channelB)},
			toA, []slackPost{toA}, []slackPost{toB}},
		{"the person loses a private project", slackProjects{privKey: private(channelA)}, slackProjects{privKey: lost},
			toA, []slackPost{toA}, nil},
		{"a second project turns private beside a private one", slackProjects{privKey: private(channelA, channelB), teamKey: publicRow()},
			slackProjects{privKey: private(channelA, channelB), teamKey: private(teamOnly, channelB)}, toA, []slackPost{toA}, []slackPost{toB}},
		{"one project is gone and the other turns private", slackProjects{privKey: publicRow(), teamKey: publicRow()}, slackProjects{teamKey: private(channelA)},
			toUnlisted, []slackPost{toUnlisted}, []slackPost{toA}},
		{"a public project stays public", slackProjects{privKey: publicRow()}, slackProjects{privKey: publicRow()},
			toUnlisted, nil, []slackPost{toUnlisted, update}},
		{"Dispatch holds a public project no more", slackProjects{privKey: publicRow()}, slackProjects{},
			toUnlisted, nil, []slackPost{toUnlisted}},
	} {
		t.Run(c.name, func(t *testing.T) {
			projects := []string{privKey}
			if _, both := c.before[teamKey]; both {
				projects = append(projects, teamKey)
			}
			b := newSlackBroker(t, c.before, projects...)
			b.post(t, c.first).served(t, "the post before the change", c.first, slackValue)
			b.dispatch.serve(t, c.after)
			for _, p := range c.refused {
				b.post(t, p).refused(t, "after the change", p)
			}
			for _, p := range c.served {
				b.post(t, p).served(t, "after the change", p, slackValue)
			}
		})
	}
}

// TestAProjectTurnedPublicLiftsItsLimitOnceTheValueIsReadAgain: the value that the proxy holds keeps the
// limit it was read under, whatever Dispatch says now, until the proxy reads the value again. For a
// session that names a project that is five minutes after the read, the release's bound less the proxy's
// own margin, and not the ten that the proxy holds a value with no bound (storedRecheck).
func TestAProjectTurnedPublicLiftsItsLimitOnceTheValueIsReadAgain(t *testing.T) {
	t.Parallel()
	b := newSlackBroker(t, slackProjects{privKey: privateRow([]string{channelA}, slackPerson)}, privKey)
	toA, toUnlisted := jsonPost(postTo(channelA)), jsonPost(postTo(unlisted))
	b.post(t, toA).served(t, "a post to the listed channel while the project is private", toA, slackValue)

	b.dispatch.serve(t, slackProjects{privKey: publicRow()})
	b.post(t, toUnlisted).refused(t, "a post to another channel on the value held from before", toUnlisted)
	b.post(t, toA).served(t, "a post to the listed channel on the value held from before", toA, slackValue)

	due := ownerChangeHeard - mintAgainBefore
	b.clock.Advance(due - time.Minute)
	b.post(t, toUnlisted).refused(t, "a post to another channel a minute before the value is due to be read again", toUnlisted)
	b.clock.Advance(2 * time.Minute)
	b.post(t, toUnlisted).served(t, "a post to another channel a minute after the value was due to be read again", toUnlisted, slackValue)
}

// TestASlackCallOnItsWayHearsItsProjectTurnPrivate: a session names a public project, so its call starts
// with no channel limit. The project turns private before anything of the call has left, and the call
// is refused.
func TestASlackCallOnItsWayHearsItsProjectTurnPrivate(t *testing.T) {
	t.Parallel()
	toUnlisted := jsonPost(postTo(unlisted))
	turned := slackProjects{privKey: privateRow([]string{channelA}, slackPerson)}

	t.Run("while the command still sends its body", func(t *testing.T) {
		b := newSlackBroker(t, slackProjects{privKey: publicRow()}, privKey)
		request, err := newRequest(t.Context(), toUnlisted.method, "https://"+boundHost+toUnlisted.path, toUnlisted.body,
			"Authorization", "Bearer "+b.password, "Content-Type", slackJSON)
		if err != nil {
			t.Fatal(err)
		}
		last := len(toUnlisted.body) - 1
		finish, done := sendHeldOpen(t, b.client, request, toUnlisted.body[:last], toUnlisted.body[last:])
		testwait.Until(t, "the proxy to carry the post", func() (int, bool) {
			carried := len(watchedGrantIDs(b.proxy))
			return carried, carried == 1
		})
		b.dispatch.serve(t, turned)
		finish()
		got := testwait.Receive(t, "the post to be answered", done)
		if got.err != nil || got.status != http.StatusForbidden || got.code != codeChannelNotAllowed {
			t.Errorf("the post answered %d %s %q (%v); want 403 %s", got.status, got.code, got.body, got.err, codeChannelNotAllowed)
		}
		if seen := b.requests(); len(seen) != 0 {
			t.Errorf("Slack got %+v; want nothing", seen)
		}
	})

	t.Run("while the proxy dials", func(t *testing.T) {
		b := newSlackBroker(t, slackProjects{privKey: publicRow()}, privKey)
		stand := projectaccesstest.NewServer(t, turned, nil)
		var turn sync.Once
		b.holdDial = func(ctx context.Context) context.Context {
			turn.Do(func() { b.dispatch.Serve(stand) })
			return ctx
		}
		b.post(t, toUnlisted).refused(t, "a post whose project turned private while the proxy dialled", toUnlisted)
	})
}

// projectRoute is a client's way to Dispatch. While lost is set, it answers a question about a project
// with a 404 that does not say that Dispatch holds no such project.
type projectRoute struct{ lost atomic.Bool }

func (p *projectRoute) RoundTrip(r *http.Request) (*http.Response, error) {
	if !p.lost.Load() || !strings.HasPrefix(r.URL.Path, "/api/v1/projects/") {
		return http.DefaultTransport.RoundTrip(r)
	}
	return &http.Response{
		Status: "404 Not Found", StatusCode: http.StatusNotFound, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"code":"NOT_FOUND"}`)),
		ContentLength: -1, Request: r,
	}, nil
}

// TestASlackCallGoesNowhereWhileDispatchSaysNothingOfItsProject: neither an outage nor a 404 of some
// other kind says that a named project is public or gone.
func TestASlackCallGoesNowhereWhileDispatchSaysNothingOfItsProject(t *testing.T) {
	t.Parallel()
	b := newSlackBroker(t, slackProjects{privKey: publicRow()}, privKey)
	stand, route := projectaccesstest.NewServer(t, slackProjects{privKey: publicRow()}, nil), &projectRoute{}
	b.machine(t).Projects = projectaccess.New(stand.URL, stand.Account, &http.Client{Transport: route})
	post := jsonPost(postTo(unlisted))
	b.post(t, post).served(t, "a post while the project is public", post, slackValue)

	stand.SetProjectsDown(true)
	b.post(t, post).unanswered(t, "a post while Dispatch answers nothing about the project")
	stand.SetProjectsDown(false)
	route.lost.Store(true)
	b.post(t, post).unanswered(t, "a post while Dispatch answers an unknown route")
	route.lost.Store(false)
	b.post(t, post).served(t, "a post once Dispatch answers that the project is public", post, slackValue)
}

// handSignIns reads every login as a sign-in that its person confirmed by hand.
type handSignIns struct{}

func (handSignIns) ReadSubject(string) identity.Subject {
	return identity.Subject{Kind: identity.SubjectSignIn, Principal: slackPerson}
}

func (handSignIns) PodPrincipal(account string) string { return account }

// TestAHandSignInsSlackCallNeedsNoNewAnswer: a login that opens the project may use the answer that the
// broker's client still keeps, so a Dispatch that is down for a moment refuses none of its calls.
func TestAHandSignInsSlackCallNeedsNoNewAnswer(t *testing.T) {
	t.Parallel()
	private := slackProjects{privKey: privateRow([]string{channelA}, slackPerson)}
	b := newSlackBroker(t, private, privKey)
	stand := projectaccesstest.NewServer(t, private, nil)
	now := time.Now()
	client := projectaccess.New(stand.URL, stand.Account, nil)
	client.UseClock(func() time.Time { return now })
	m := b.machine(t)
	m.Projects, m.Subjects = client, handSignIns{}
	toA, toUnlisted := jsonPost(postTo(channelA)), jsonPost(postTo(unlisted))
	b.post(t, toA).served(t, "a post to the listed channel", toA, slackValue)
	stand.SetProjectsDown(true)
	b.post(t, toA).served(t, "the same post while Dispatch is down", toA, slackValue)
	b.post(t, toUnlisted).refused(t, "a post to another channel while Dispatch is down", toUnlisted)
}

// TestASessionThatNamesNoProjectAsksDispatchNothingToPost: no project can limit such a session.
func TestASessionThatNamesNoProjectAsksDispatchNothingToPost(t *testing.T) {
	t.Parallel()
	// The store refuses an enrollment whose list of projects is null.
	b := newSlackBroker(t, slackProjects{}, []string{}...)
	stand := b.dispatch.serve(t, slackProjects{privKey: privateRow(nil, slackInsider)})
	post := jsonPost(postTo(unlisted))
	b.post(t, post).served(t, "a post of a session that names no project", post, slackValue)
	if asked := stand.ProjectCalls(); asked != 0 {
		t.Errorf("the post asked Dispatch %d questions about a project; want none", asked)
	}
}
