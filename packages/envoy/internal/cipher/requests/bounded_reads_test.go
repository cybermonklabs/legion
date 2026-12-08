// bounded_reads_test.go holds the request machine's reads of Dispatch under a request's deadline
// to their reserves: the revoke's (revokeReadReserve), the session rule's (sessionRuleReserve) and
// the airlock's channel limit (channelReadReserve) each end early enough, while Dispatch takes the
// broker's calls and answers none, that what the request does after them answers within its
// deadline.
package requests

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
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
	if err := st.KeepProjectStanding(t.Context(), person, project, standing); err != nil {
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
// deadline, the kept answers decide both, and the transaction has its time. The arrival is set
// back under wire.RelayedDeadline, leaving the reserve and 500 ms for its read.
//
// Control: the person rule's read on the request's context, and the revoke fails at the bound,
// its transaction begun on an ended context.
func TestARevokeByALoginTheGrantDoesNotNameEndsItWhileDispatchHangs(t *testing.T) {
	// Not parallel: it holds the revoke to wire.RelayedDeadline on the wall clock.
	// Each kept-answer read has a one-second timeout independent of the route's context.
	// The package's parallel tests could exhaust that timeout.
	m, _, _ := newJudgeFixture(t)
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())
	grantID := judgedGrant(t, m, pod, podKey, 600, "SHARED_KEY")
	if err := m.Store.KeepPersonAnswer(t.Context(), insider, projectaccess.MemberFull, new(false), time.Now().Add(-time.Minute), nil); err != nil {
		t.Fatalf("keep %s as a full member who is not held: %v", insider, err)
	}
	keepProject(t, m.Store, insider, "INFRA", projectaccess.VisibilityPrivate)
	p := silentKeptProcess(t, m.Store)
	m.Projects = p.client

	arrived := time.Now().Add(-(wire.RelayedDeadline - revokeReadReserve - 500*time.Millisecond))
	deadline := arrived.Add(wire.RelayedDeadline)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	err := m.RevokeByApprover(ctx, grantID, insider, record.HumanActor(insider))
	if ended := time.Now(); err != nil || !ended.Before(deadline) {
		t.Fatalf("RevokeByApprover(the judged grant, %s) while Dispatch hangs = %v at %s; want it ended before %s, the route's bound %v after arrival", insider, err, ended, deadline, wire.RelayedDeadline)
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

// TestAnAirlockReleaseRecordsItsUseThoughItsChannelReadsHang: a session of the fixture's operator
// naming PRIV, private with the operator on its list, holds a grant of SLACK_TOKEN, whose
// project-channels tag makes the airlock's release read PRIV's channels (channelLimit). Dispatch
// answers the release's checks and then takes every call and answers none, so the channel limit's
// read of PRIV, whose answer the checks read is gone from the cache, hangs. The release
// (AirlockValues), under a deadline, answers SLACK_TOKEN limited to no channel, as while Dispatch
// does not answer, and writes its grant.used row within the deadline: the channel limit's reads
// end channelReadReserve before it, so the row's transaction (auditGrantUsed) has its time. The
// arrival is set back under the route's actual wire.ReleaseDeadline, leaving the reserve and
// 500 ms for its read rather than waiting through the earlier part of the route.
//
// Control: channelLimit's reads on the release's context, and the release fails at the deadline
// with no grant.used row.
func TestAnAirlockReleaseRecordsItsUseThoughItsChannelReadsHang(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newProjectFixture(t, bound(rule(slackToken, "slack")), publicTeam)
	dispatch := answerFrom(t, m, slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1"}}, publicTeam))
	nameProjects(t, m, enr, privProject)
	_, grantID := grantOf(t, m, enr, key, "post the release notes", slackToken)
	front := newAnsweredOnce(t, projectaccess.New(dispatch.URL, dispatch.Account, nil))
	m.Projects = front

	arrived := time.Now().Add(-(wire.ReleaseDeadline - channelReadReserve - 500*time.Millisecond))
	deadline := arrived.Add(wire.ReleaseDeadline)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	values, _, err := m.AirlockValues(ctx, grantID)
	if ended := time.Now(); err != nil || !ended.Before(deadline) {
		t.Fatalf("AirlockValues while the channel limit's reads hang = %v at %s; want the values before %s, the route's bound %v after arrival", err, ended, deadline, wire.ReleaseDeadline)
	}
	if got := values[slackToken]; !got.Limited || got.Channels == nil || len(got.Channels) != 0 {
		t.Errorf("%s is released with Limited=%v Channels=%#v; want it limited to no channel, as while Dispatch does not answer", slackToken, got.Limited, got.Channels)
	}
	if used := grantUsedDetails(t, m, grantID); len(used) != 1 || used[0]["airlock"] != true {
		t.Errorf("the release's grant.used rows = %v; want one, the airlock's", used)
	}
	if front.hungAsks.Load() == 0 {
		t.Fatal("no read went to the Dispatch that hangs: the channel limit asked Dispatch nothing, and the test is blind")
	}
}

// TestANonHoldersReleaseIsRefusedNotYoursWhileDispatchHangs: a session of the fixture's operator
// naming PRIV holds a grant of AUTO_TOKEN, which carries no project tag, asked with a reason naming
// TEAM-7, TEAM public; a second session of the same operator, naming PRIV too, asks for the grant's
// values. Dispatch takes every call and answers none; the broker kept, a minute ago, that the
// operator may see PRIV and that TEAM is public. Under a deadline the second session is refused
// ErrNotYours (403 NOT_YOURS) within it: the session rule's two reads (hideFromSession), PRIV for
// the operator and TEAM for nobody, end sessionRuleReserve before the deadline, the kept answers
// show both, and the owner check that refuses the session (checkRelease) has its time. The arrival
// is set back under the route's actual wire.ReleaseDeadline, leaving the reserve and 500 ms for
// its read rather than waiting through the earlier part of the route.
//
// Control: the session rule's reads on the request's context, and the release fails at the
// deadline rather than answer its refusal.
func TestANonHoldersReleaseIsRefusedNotYoursWhileDispatchHangs(t *testing.T) {
	// Not parallel: it holds the release to wire.ReleaseDeadline on the wall clock.
	// Each kept-answer read has a one-second timeout independent of the route's context.
	// The package's parallel tests could exhaust that timeout.
	m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	nameProjects(t, m, enr, privProject)
	_, grantID := grantOf(t, m, enr, key, "TEAM-7: deploy the release", "AUTO_TOKEN")
	other, _ := newEnrollment(t, m.Store, "session", "box-other-"+t.Name(), new(fixtureOperator), nil)
	nameProjects(t, m, other, privProject)
	keepProject(t, m.Store, fixtureOperator, privProject, projectaccess.VisibilityPrivate)
	keepProject(t, m.Store, "", teamProject, projectaccess.VisibilityPublic)
	p := silentKeptProcess(t, m.Store)
	m.Projects = p.client

	arrived := time.Now().Add(-(wire.ReleaseDeadline - sessionRuleReserve - 500*time.Millisecond))
	deadline := arrived.Add(wire.ReleaseDeadline)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	release, err := m.Values(ctx, grantID, other, ReleaseCall{})
	if ended := time.Now(); !errors.Is(err, ErrNotYours) || !ended.Before(deadline) {
		t.Fatalf("Values(the grant, another session) while Dispatch hangs = %v, %v at %s; want ErrNotYours before %s, the route's bound %v after arrival", release.Values, err, ended, deadline, wire.ReleaseDeadline)
	}
	if p.projectUnchecked(t, "visible") == 0 || p.projectUnchecked(t, projectaccess.VisibilityPublic) == 0 {
		t.Fatal("the session rule was decided by no kept answer of PRIV or of TEAM: Dispatch's silence decided nothing, and the test is blind")
	}
}
