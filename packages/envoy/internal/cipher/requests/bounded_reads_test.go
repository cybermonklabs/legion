package requests

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// silentKeptProcess is a broker process's Dispatch client as cmd/cipherd builds one, keeping its
// answers in st, over a Dispatch that takes every call and answers none until the test ends
// (projectaccesstest.NewSilent): a process restarted during an outage that hangs, whose reads the
// answers st kept decide. Its clock stands still, as newKeptProcess's does; the read limits under
// test are measured from the wall clock (projectaccess.ReadDeadline), not from it.
func silentKeptProcess(t *testing.T, st *store.Store) keptProcess {
	t.Helper()
	p := keptProcess{
		client:   projectaccess.New(projectaccesstest.NewSilent(t), projectaccesstest.StaticAccount("token"), nil),
		logs:     &logtest.Recorder{},
		registry: metrics.New(),
	}
	now := time.Now()
	p.client.UseClock(func() time.Time { return now })
	p.client.Keep(st, slog.New(p.logs), p.registry)
	return p
}

// keepProject writes to st Dispatch's answer, asked a minute ago, that person may see project, of
// visibility: what a broker keeps of an answer Dispatch gave it before an outage.
func keepProject(t *testing.T, st *store.Store, person, project, visibility string) {
	t.Helper()
	standing := store.ProjectStanding{Visibility: visibility, Visible: true, AskedAt: time.Now().Add(-time.Minute)}
	if err := st.KeepProjectStanding(t.Context(), person, project, standing, nil); err != nil {
		t.Fatalf("keep %q's answer for %s: %v", person, project, err)
	}
}

// TestARevokeByALoginTheGrantDoesNotNameEndsItWhileDispatchHangs: the model judge approved
// SHARED_KEY on a service's pod in anyone's stead, so the grant's approver is
// record.AnyoneApprover and it names no person, and its reason names INFRA-1353, a private project
// whose list names carol. Dispatch then takes every call and answers none; the broker kept, a
// minute ago, that carol may see INFRA and that she is a full member. Her revoke, on the route's
// bound (wire.RelayedDeadline), ends the grant within the bound: the person rule's read of INFRA
// (hideUnseenGrant) and her member kind's (revokeApproves) end revokeReadReserve before the
// deadline, the kept answers decide both, and the transaction has its time.
//
// Control: the person rule's read on the request's context, and the revoke fails at the bound,
// its transaction begun on an ended context.
// If this test fails because it is brittle, delete it.
func TestARevokeByALoginTheGrantDoesNotNameEndsItWhileDispatchHangs(t *testing.T) {
	t.Parallel()
	m, _, _ := newJudgeFixture(t)
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())
	grantID := judgedGrant(t, m, pod, podKey, 600, "SHARED_KEY")
	if err := m.Store.KeepPersonAnswer(t.Context(), insider, projectaccess.MemberFull, new(false), time.Now().Add(-time.Minute), nil, 0); err != nil {
		t.Fatalf("keep %s as a full member who is not held: %v", insider, err)
	}
	keepProject(t, m.Store, insider, "INFRA", projectaccess.VisibilityPrivate)
	p := silentKeptProcess(t, m.Store)
	m.Projects = p.client

	ctx, cancel := context.WithTimeout(t.Context(), wire.RelayedDeadline)
	defer cancel()
	start := time.Now()
	err := m.RevokeByApprover(ctx, grantID, insider, record.HumanActor(insider))
	took := time.Since(start)
	if err != nil || took >= wire.RelayedDeadline {
		t.Fatalf("RevokeByApprover(the judged grant, %s) while Dispatch hangs = %v after %v; want it ended within the route's bound, %v", insider, err, took, wire.RelayedDeadline)
	}
	requireRevokedBy(t, m, grantID, insider)
	if p.projectUnchecked(t, "visible") == 0 || p.unchecked(t, projectaccess.MemberFull) == 0 {
		t.Fatal("the revoke was decided by no kept project answer or no kept member kind: Dispatch's silence decided nothing, and the test is blind")
	}
}

// answeredOnce is a projectaccess.Access that sends each question, the states of a list of
// projects, a person's answer for one project or a person's member kind, to answers the first time
// it is asked, and every later ask of it to hung, a Dispatch that takes the call and answers none:
// Dispatch answers a release's checks and then hangs, and a question asked again finds no answer
// in the client's cache, as one does once the answer its checks read has aged past
// projectaccess.CacheTTL. hungAsks counts the asks sent to hung.
type answeredOnce struct {
	answers, hung projectaccess.Access
	mu            sync.Mutex
	asked         map[string]bool
	hungAsks      atomic.Int32
}

func newAnsweredOnce(t *testing.T, answers projectaccess.Access) *answeredOnce {
	t.Helper()
	hung := projectaccess.New(projectaccesstest.NewSilent(t), projectaccesstest.StaticAccount("token"), nil)
	return &answeredOnce{answers: answers, hung: hung, asked: map[string]bool{}}
}

// source is where question goes: to answers the first time it is asked, and to hung every time
// after.
func (a *answeredOnce) source(question ...string) projectaccess.Access {
	key := strings.Join(question, "\x00")
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asked[key] {
		a.hungAsks.Add(1)
		return a.hung
	}
	a.asked[key] = true
	return a.answers
}

func (a *answeredOnce) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	return a.source("access", project, person).Access(ctx, project, person)
}

func (a *answeredOnce) MemberKind(ctx context.Context, person string) (string, error) {
	return a.source("member kind", person).MemberKind(ctx, person)
}

func (a *answeredOnce) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return a.source(append([]string{"states"}, projects...)...).States(ctx, projects)
}

// TestAConnectionWhoseChannelsAreUnreadIsRefusedAndEndsNothing: a session of the fixture's operator
// names PRIV, private with the operator on its list, and holds a grant of SLACK_TOKEN, whose
// project-channels tag makes each connection read PRIV's channels (channelsOf). Dispatch answers the
// connection's other questions and then takes every call and answers none. The connection is
// ErrProjectAccessUnavailable at its bound, which the proxy answers 503, and no connection limited
// to no channel, which would end the calls of a session that lost nothing. Once Dispatch answers,
// the same password opens a connection limited to the owner's channels.
//
// The second half: the same grant holds PRIV_KEY too, and the operator loses PRIV. The grant ends for
// good at the connection, though the channels of TEAM, the other private project that the session
// names, cannot be read.
//
// Control: a failed question answered as no channel, and the first half is handed a connection; the
// channels read before the project rule decides, and the second is refused as unread.
// If this test fails because it is brittle, delete it.
func TestAConnectionWhoseChannelsAreUnreadIsRefusedAndEndsNothing(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, password string, m *Machine) (AirlockConnection, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		return m.AirlockConnection(ctx, password)
	}
	t.Run("the channels alone", func(t *testing.T) {
		m, enr, key, _ := newProjectFixture(t, bound(rule(slackToken, "slack")), publicTeam)
		dispatch := answerFrom(t, m, slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1"}}, publicTeam))
		nameProjects(t, m, enr, privProject)
		_, grantID := grantOf(t, m, enr, key, "post the release notes", slackToken)
		password := passwordOf(t, m, enr, grantID)
		front := newAnsweredOnce(t, projectaccess.New(dispatch.URL, dispatch.Account, nil))
		m.Projects = front

		if connection, err := open(t, password, m); !errors.Is(err, ErrProjectAccessUnavailable) {
			t.Fatalf("AirlockConnection while the question for PRIV's channels hangs = %+v, %v; want ErrProjectAccessUnavailable", connection, err)
		}
		if front.hungAsks.Load() == 0 {
			t.Fatal("no question went to the Dispatch that hangs: the test is blind")
		}
		m.Projects = front.answers
		connection, err := open(t, password, m)
		if got := connection.Names[slackToken]; err != nil || !got.Limited || !slices.Equal(got.Channels, []string{"C0ALLOWED1"}) {
			t.Fatalf("AirlockConnection once Dispatch answers = %+v, %v; want the grant live and limited to C0ALLOWED1", connection, err)
		}
	})
	t.Run("the channels of a grant that the project rule ends", func(t *testing.T) {
		m, enr, key, _ := newProjectFixture(t, bound(rule(slackToken, "slack"), rule("PRIV_KEY", "example")), publicTeam)
		answerFrom(t, m, slackRows(projectaccesstest.Row{}, privateTeam(fixtureOperator)))
		nameProjects(t, m, enr, teamProject, privProject)
		_, grantID := grantOf(t, m, enr, key, "post the release notes", slackToken, "PRIV_KEY")
		password := passwordOf(t, m, enr, grantID)
		lost := slackRows(projectaccesstest.Row{Listed: []string{insider}}, privateTeam(fixtureOperator))
		dispatch := answerFrom(t, m, lost)
		m.Projects = newAnsweredOnce(t, projectaccess.New(dispatch.URL, dispatch.Account, nil))

		if connection, err := open(t, password, m); !errors.Is(err, errProjectNotNamed) {
			t.Fatalf("AirlockConnection of a grant whose person lost PRIV, while the question for TEAM's channels hangs = %+v, %v; want errProjectNotNamed", connection, err)
		}
	})
}

// TestANonHoldersReleaseIsRefusedNotYoursWhileDispatchHangs: a session of the fixture's operator
// naming PRIV holds a grant of AUTO_TOKEN, which carries no project tag, asked with a reason naming
// TEAM-7, TEAM public; a second session of the same operator, naming PRIV too, asks for the grant's
// values. Dispatch takes every call and answers none; the broker kept, a minute ago, that the
// operator may see PRIV and that TEAM is public. Under a deadline the second session is refused
// ErrNotYours (403 NOT_YOURS) within it: the session rule's two reads (hideFromSession), PRIV for
// the operator and TEAM for nobody, end sessionRuleReserve before the deadline, the kept answers
// show both, and the owner check that refuses the session (checkRelease) has its time. The reserve
// is measured from the deadline, so the test's 4 seconds stand for the release route's 25.
//
// Control: the session rule's reads on the request's context, and the release fails at the
// deadline rather than answer its refusal.
// If this test fails because it is brittle, delete it.
func TestANonHoldersReleaseIsRefusedNotYoursWhileDispatchHangs(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	nameProjects(t, m, enr, privProject)
	_, grantID := grantOf(t, m, enr, key, "TEAM-7: deploy the release", "AUTO_TOKEN")
	other, _ := newEnrollment(t, m.Store, "session", "box-other-"+t.Name(), new(fixtureOperator), nil)
	nameProjects(t, m, other, privProject)
	keepProject(t, m.Store, fixtureOperator, privProject, projectaccess.VisibilityPrivate)
	keepProject(t, m.Store, "", teamProject, projectaccess.VisibilityPublic)
	p := silentKeptProcess(t, m.Store)
	m.Projects = p.client

	const deadline = 4 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	defer cancel()
	start := time.Now()
	release, err := m.Values(ctx, grantID, other, ReleaseCall{})
	took := time.Since(start)
	if !errors.Is(err, ErrNotYours) || took >= deadline {
		t.Fatalf("Values(the grant, another session) while Dispatch hangs = %v, %v after %v; want ErrNotYours within the %v deadline", release.Values, err, took, deadline)
	}
	if p.projectUnchecked(t, "visible") == 0 || p.projectUnchecked(t, projectaccess.VisibilityPublic) == 0 {
		t.Fatal("the session rule was decided by no kept answer of PRIV or of TEAM: Dispatch's silence decided nothing, and the test is blind")
	}
}
