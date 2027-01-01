package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newProject is a project that Dispatch does not hold until a test makes it.
const newProject = "NEWP"

// errNoGrant and errNotListed are a request that is not granted and a row that a list leaves out.
var (
	errNoGrant   = errors.New("no grant")
	errNotListed = errors.New("not listed")
)

// lossCopy is the copy of the broker that is not told of the loss, which the other copy stores in the
// database that both share. session is one of fixtureOperator.
type lossCopy struct {
	*Machine
	session  string
	key      *ecdsa.PrivateKey
	dispatch *projectaccesstest.Server
}

// newLossCopy is that copy with nothing in its memory. session names projects, and PRIV_KEY is behind the
// airlock where proxied is set.
func newLossCopy(t *testing.T, proxied bool, team projectaccesstest.Row, projects ...string) lossCopy {
	t.Helper()
	var rules proxyrules.Rules
	if proxied {
		rules = bound(rule("PRIV_KEY", "example"))
	}
	m, session, key, dispatch := newProjectFixture(t, rules, team)
	dispatch.SetRow(privProject, projectaccesstest.Row{Visibility: "private", Owner: otherPerson, Listed: []string{fixtureOperator, insider, outsider}})
	nameProjects(t, m, session, projects...)
	c := lossCopy{Machine: m, session: session, key: key, dispatch: dispatch}
	c.restart(m.Store)
	return c
}

// restart empties the memory of the copy, which keeps its answers in kept from then on.
func (c lossCopy) restart(kept projectaccess.Keeper) {
	c.Projects = newKeptProcess(c.dispatch, kept).client
}

// lossAsks is what one path answers with: nil where it lets the asker in. The answers of Dispatch that
// before needs are in the memory of the copy when the loss comes; without before they are those of
// lost and others.
type lossAsks struct {
	before       []func() error
	lost, others func() error
	want         error
}

// sessionOf is a session of person that names projects, and a grant of secret that it holds.
func (c lossCopy) sessionOf(t *testing.T, person, secret string, projects ...string) (session, grant string) {
	t.Helper()
	session, key := newEnrollment(t, c.Store, "session", "loss-"+person+"-"+uuid.NewString(), new(person), nil)
	nameProjects(t, c.Machine, session, projects...)
	_, grant = grantOf(t, c.Machine, session, key, "read it", secret)
	return session, grant
}

func (c lossCopy) values(t *testing.T, grant, session, secret string) func() error {
	return func() error {
		release, err := c.Values(t.Context(), grant, session, ReleaseCall{})
		if err == nil && release.Values[secret] == "" {
			return fmt.Errorf("the release holds no %s", secret)
		}
		return err
	}
}

func (c lossCopy) asks(t *testing.T, session string, key *ecdsa.PrivateKey, secret string) func() error {
	return func() error {
		request, err := c.Create(t.Context(), fixturePrincipal(t, c.Machine, session), signRequest(t, c.Machine, key, "read it", secret), "")
		if err == nil && request.State != "granted" {
			return fmt.Errorf("%w: %s", errNoGrant, request.State)
		}
		return err
	}
}

func (c lossCopy) connects(t *testing.T, grant, session, secret string) func() error {
	t.Helper()
	if _, err := c.Values(t.Context(), grant, session, ReleaseCall{}); err != nil {
		t.Fatalf("Values of %s: %v", secret, err)
	}
	placeholder := placeholderRows(t, c.Machine, grant)[secret+"/"+SlotValue]
	return func() error {
		_, err := c.AirlockConnection(t.Context(), placeholder)
		return err
	}
}

// proxies is the airlock's read of the grants of session that hold secret.
func (c lossCopy) proxies(t *testing.T, session, secret string) func() error {
	return func() error {
		held, err := c.ProxyGrantsOfEnrollment(t.Context(), session, "", []string{secret})
		if err == nil && len(held) == 0 {
			return errNoGrant
		}
		return err
	}
}

func (c lossCopy) judges(t *testing.T, session, secret string) func() error {
	return func() error {
		decision, _, _, err := c.JudgePolicy(t.Context(), session, secret)
		if err == nil && decision.Outcome == policy.Deny {
			return errNoGrant
		}
		return err
	}
}

// waiting is a request for the shared SHARED_KEY that waits on every signed-in person, for reason.
func (c lossCopy) waiting(t *testing.T, reason string) Request {
	t.Helper()
	pod, key := everyonesPod(t, c.Machine, "pod-loss", "")
	request, err := c.Create(t.Context(), fixturePrincipal(t, c.Machine, pod), signRequest(t, c.Machine, key, reason, "SHARED_KEY"), "")
	if err != nil || request.RecordID == nil {
		t.Fatalf("Create(SHARED_KEY) = %+v, %v; want pending", request, err)
	}
	return request
}

func (c lossCopy) decides(t *testing.T, recordID, person string, approve bool) func() error {
	return func() error {
		decision, err := c.ApplyDecision(t.Context(), recordID, approve, person)
		if err == nil && approve && decision.GrantID == "" {
			return fmt.Errorf("%w: %s", errNoGrant, decision.State)
		}
		return err
	}
}

func (c lossCopy) opens(t *testing.T, recordID, person string) func() error {
	return func() error {
		_, err := c.ReadRecordFor(t.Context(), recordID, person)
		return err
	}
}

func (c lossCopy) lists(t *testing.T, recordID, person string) func() error {
	return func() error {
		rows, err := c.PendingForApprover(t.Context(), person, PendingStates{})
		if err == nil && !slices.ContainsFunc(rows, func(row PendingSummary) bool { return row.RecordID == recordID }) {
			return errNotListed
		}
		return err
	}
}

func (c lossCopy) listsGrant(t *testing.T, grant, person string) func() error {
	return func() error {
		rows, err := c.GrantsForApprover(t.Context(), person)
		if err == nil && !slices.ContainsFunc(rows, func(row ApproverGrant) bool { return row.GrantID == grant }) {
			return errNotListed
		}
		return err
	}
}

func (c lossCopy) revokes(t *testing.T, grant, person string) func() error {
	return func() error { return c.RevokeByApprover(t.Context(), grant, person, record.HumanActor(person)) }
}

// dismisses is person's dismissal of a request whose deadline has passed, for reason.
func (c lossCopy) dismisses(t *testing.T, reason, person string) func() error {
	t.Helper()
	request := c.waiting(t, reason)
	pastDeadline(t, c.Machine, request.ID)
	return func() error {
		_, err := c.Dismiss(t.Context(), *request.RecordID, person)
		return err
	}
}

// decided is both people's look at the record, which fills the memory of the copy, and then the first
// one's decision on it.
func (c lossCopy) decided(t *testing.T, recordID, loses, keeps string, approve bool, want error) lossAsks {
	return lossAsks{
		before: []func() error{c.opens(t, recordID, loses), c.opens(t, recordID, keeps), c.lists(t, recordID, loses), c.lists(t, recordID, keeps)},
		lost:   c.decides(t, recordID, loses, approve),
		others: c.decides(t, recordID, keeps, approve),
		want:   want,
	}
}

// TestNoCopyLetsInOnItsMemoryAfterALoss is two copies of the broker on one database. One has
// Dispatch's answers in its memory, less than projectaccess.CacheTTL old by its clock, when the other
// one is told of a loss. The first one then lets nobody in on such an answer, and lets in each person
// who lost nothing.
func TestNoCopyLetsInOnItsMemoryAfterALoss(t *testing.T) {
	t.Parallel()
	losesPRIV := func(person string) wire.AccessLoss { return wire.AccessLoss{Person: person, Project: privProject} }
	limited := func(person string) wire.AccessLoss { return wire.AccessLoss{Person: person, Limited: true} }
	turnedPrivate := wire.AccessLoss{Project: teamProject}
	usesGrant := func(use func(c lossCopy, t *testing.T, grant, session, secret string) func() error) func(*testing.T, lossCopy) lossAsks {
		return func(t *testing.T, c lossCopy) lossAsks {
			_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
			session, other := c.sessionOf(t, insider, "PRIV_KEY", privProject)
			return lossAsks{lost: use(c, t, grant, c.session, "PRIV_KEY"), others: use(c, t, other, session, "PRIV_KEY"), want: ErrGrantNotLive}
		}
	}
	releases, connects := usesGrant(lossCopy.values), usesGrant(lossCopy.connects)
	asks := func(t *testing.T, c lossCopy) lossAsks {
		session, key := newEnrollment(t, c.Store, "session", "loss-asks-"+t.Name(), new(insider), nil)
		nameProjects(t, c.Machine, session, privProject)
		return lossAsks{lost: c.asks(t, c.session, c.key, "PRIV_KEY"), others: c.asks(t, session, key, "PRIV_KEY"), want: errNoGrant}
	}
	proxied := func(want error) func(*testing.T, lossCopy) lossAsks {
		return func(t *testing.T, c lossCopy) lossAsks {
			_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
			session, other := c.sessionOf(t, insider, "PRIV_KEY", privProject)
			c.connects(t, grant, c.session, "PRIV_KEY")
			c.connects(t, other, session, "PRIV_KEY")
			return lossAsks{lost: c.proxies(t, c.session, "PRIV_KEY"), others: c.proxies(t, session, "PRIV_KEY"), want: want}
		}
	}
	airlockValues := func(t *testing.T, c lossCopy) lossAsks {
		_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
		_, other := c.sessionOf(t, insider, "PRIV_KEY", privProject)
		values := func(grant string) func() error {
			return func() error {
				_, _, err := c.AirlockValues(t.Context(), grant)
				return err
			}
		}
		return lossAsks{lost: values(grant), others: values(other), want: ErrGrantNotLive}
	}
	judged := func(t *testing.T, c lossCopy) lossAsks {
		session, _ := c.sessionOf(t, insider, "PRIV_KEY", privProject)
		return lossAsks{lost: c.judges(t, c.session, "PRIV_KEY"), others: c.judges(t, session, "PRIV_KEY"), want: errNoGrant}
	}
	for _, row := range []struct {
		name    string
		proxied bool
		loss    wire.AccessLoss
		asks    func(*testing.T, lossCopy) lossAsks
	}{
		{name: "a release after a lost project", loss: losesPRIV(fixtureOperator), asks: releases},
		{name: "a release after the person became limited", loss: limited(fixtureOperator), asks: releases},
		{name: "a release after the project turned private", loss: turnedPrivate, asks: func(t *testing.T, c lossCopy) lossAsks {
			_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "TEAM_TOKEN")
			session, other := c.sessionOf(t, fixtureOperator, "TEAM_TOKEN", teamProject)
			return lossAsks{lost: c.values(t, grant, c.session, "TEAM_TOKEN"), others: c.values(t, other, session, "TEAM_TOKEN"), want: ErrGrantNotLive}
		}},
		{name: "a request after a lost project", loss: losesPRIV(fixtureOperator), asks: asks},
		{name: "a request after the person became limited", loss: limited(fixtureOperator), asks: asks},
		{name: "the policy for the judge after a lost project", loss: losesPRIV(fixtureOperator), asks: judged},
		{name: "the policy for the judge after the person became limited", loss: limited(fixtureOperator), asks: judged},
		{name: "the project check for the judge after the project turned private", loss: turnedPrivate, asks: func(t *testing.T, c lossCopy) lossAsks {
			nameProjects(t, c.Machine, c.session)
			judges := func(reason string) func() error {
				return func() error {
					refer, err := c.JudgeProject(t.Context(), c.session, "AUTO_TOKEN", reason)
					if refer {
						return errNoGrant
					}
					return err
				}
			}
			return lossAsks{lost: judges("TEAM-4: rotate the key"), others: judges("rotate the key"), want: errNoGrant}
		}},
		{name: "an airlock connection after a lost project", proxied: true, loss: losesPRIV(fixtureOperator), asks: connects},
		{name: "an airlock connection after the person became limited", proxied: true, loss: limited(fixtureOperator), asks: connects},
		{name: "the values for the airlock after a lost project", proxied: true, loss: losesPRIV(fixtureOperator), asks: airlockValues},
		{name: "the grants for the airlock after a lost project", proxied: true, loss: losesPRIV(fixtureOperator), asks: proxied(errNoGrant)},
		{name: "the grants for the airlock after the person became limited", proxied: true, loss: limited(fixtureOperator), asks: proxied(ErrGrantNotLive)},
		{name: "an approval after a lost project", loss: losesPRIV(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			return c.decided(t, *c.waiting(t, "PRIV-3: rotate the key").RecordID, insider, otherPerson, true, pgx.ErrNoRows)
		}},
		{name: "a refusal after a lost project", loss: losesPRIV(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			return c.decided(t, *c.waiting(t, "PRIV-3: rotate the key").RecordID, insider, otherPerson, false, pgx.ErrNoRows)
		}},
		{name: "an approval after the project turned private", loss: turnedPrivate, asks: func(t *testing.T, c lossCopy) lossAsks {
			return c.decided(t, *c.waiting(t, "TEAM-3: rotate the key").RecordID, insider, otherPerson, true, pgx.ErrNoRows)
		}},
		{name: "an approval after the person became limited", loss: limited(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			return c.decided(t, *c.waiting(t, "rotate the key").RecordID, insider, otherPerson, true, record.ErrNotApprover)
		}},
		{name: "the page after a lost project", loss: losesPRIV(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			id := *c.waiting(t, "PRIV-3: rotate the key").RecordID
			return lossAsks{lost: c.opens(t, id, insider), others: c.opens(t, id, otherPerson), want: pgx.ErrNoRows}
		}},
		{name: "the form of the page after the person became limited", loss: limited(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			decides := func(person string) func() error {
				return func() error {
					may, err := c.DecidesSecrets(t.Context(), person)
					if err == nil && !may {
						return record.ErrNotApprover
					}
					return err
				}
			}
			return lossAsks{lost: decides(insider), others: decides(otherPerson), want: record.ErrNotApprover}
		}},
		{name: "the pending list after a lost project", loss: losesPRIV(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			id := *c.waiting(t, "PRIV-3: rotate the key").RecordID
			return lossAsks{lost: c.lists(t, id, insider), others: c.lists(t, id, otherPerson), want: errNotListed}
		}},
		{name: "the pending list after the project turned private", loss: turnedPrivate, asks: func(t *testing.T, c lossCopy) lossAsks {
			id := *c.waiting(t, "TEAM-3: rotate the key").RecordID
			return lossAsks{lost: c.lists(t, id, insider), others: c.lists(t, id, otherPerson), want: errNotListed}
		}},
		{name: "the pending list after the person became limited", loss: limited(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			id := *c.waiting(t, "rotate the key").RecordID
			return lossAsks{lost: c.lists(t, id, insider), others: c.lists(t, id, otherPerson), want: errNotListed}
		}},
		{name: "the pending list after the loss of a project made since", loss: wire.AccessLoss{Person: insider, Project: newProject}, asks: func(t *testing.T, c lossCopy) lossAsks {
			id := *c.waiting(t, newProject+"-3: rotate the key").RecordID
			return lossAsks{lost: c.lists(t, id, insider), others: c.lists(t, id, otherPerson), want: errNotListed}
		}},
		{name: "the grant list after a lost project", loss: losesPRIV(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			id := grantList.row(t, c.Machine, "pod-loss-grant", "PRIV-3: rotate the key")
			return lossAsks{lost: c.listsGrant(t, id, insider), others: c.listsGrant(t, id, outsider), want: errNotListed}
		}},
		{name: "the grant list after the person became limited", loss: limited(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			id := grantList.row(t, c.Machine, "pod-loss-grant", "rotate the key")
			return lossAsks{lost: c.listsGrant(t, id, insider), others: c.listsGrant(t, id, outsider), want: errNotListed}
		}},
		{name: "a revoke by an approver after the person became limited", loss: limited(insider), asks: func(t *testing.T, c lossCopy) lossAsks {
			id := grantList.row(t, c.Machine, "pod-loss-grant", "rotate the key")
			return lossAsks{
				before: []func() error{c.listsGrant(t, id, insider), c.listsGrant(t, id, outsider)},
				lost:   c.revokes(t, id, insider), others: c.revokes(t, id, outsider), want: ErrNotApprover,
			}
		}},
		{name: "the request of another session after a lost project", loss: losesPRIV(fixtureOperator), asks: func(t *testing.T, c lossCopy) lossAsks {
			session, _ := c.sessionOf(t, insider, "PRIV_KEY", privProject)
			id := c.waiting(t, "PRIV-3: rotate the key").ID
			reads := func(session string) func() error {
				return func() error { return c.HideRequestFromSession(t.Context(), id, session) }
			}
			return lossAsks{lost: reads(c.session), others: reads(session), want: pgx.ErrNoRows}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newLossCopy(t, row.proxied, publicTeam, privProject)
			asks := row.asks(t, c)
			remembered := asks.before == nil
			if remembered {
				asks.before = []func() error{asks.lost, asks.others}
			}
			for i, before := range asks.before {
				if err := before(); err != nil {
					t.Fatalf("before the loss, look %d = %v; want nil", i, err)
				}
			}
			asked := c.dispatch.Calls()
			for i, before := range asks.before {
				if err := before(); err != nil {
					t.Fatalf("before the loss, look %d again = %v; want nil", i, err)
				}
			}
			if calls := c.dispatch.Calls(); calls != asked {
				t.Fatalf("Dispatch was asked %d times again before the loss, so the copy does not answer from its memory", calls-asked)
			}

			c.loses(t, row.loss)
			if err := asks.lost(); !errors.Is(err, asks.want) {
				t.Fatalf("after the loss = %v; want %v", err, asks.want)
			}
			asked = c.dispatch.Calls()
			if err := asks.others(); err != nil {
				t.Errorf("somebody who lost nothing = %v; want nil", err)
			}
			if calls := c.dispatch.Calls(); remembered && row.loss.Person != "" && calls != asked {
				t.Errorf("Dispatch was asked %d times about somebody who lost nothing; want 0, since the copy remembers the answers", calls-asked)
			}
		})
	}
}

// TestALossBetweenTwoQuestionsOfOneDecision is a decision that asks Dispatch several questions one after
// another. Its last one is the nth about last, and the loss comes while the answer to it is on its way, so
// that it takes from the decision what an earlier answer gave.
func TestALossBetweenTwoQuestionsOfOneDecision(t *testing.T) {
	t.Parallel()
	losesPRIV := func(person string) wire.AccessLoss { return wire.AccessLoss{Person: person, Project: privProject} }
	limited := wire.AccessLoss{Person: fixtureOperator, Limited: true}
	granted := func(t *testing.T, c lossCopy) (grant string) {
		_, grant = grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
		return grant
	}
	for _, row := range []struct {
		name    string
		proxied bool
		loss    wire.AccessLoss
		last    string
		nth     int
		asks    func(*testing.T, lossCopy) func() error
		want    error
	}{
		{name: "a release after a lost project", loss: losesPRIV(fixtureOperator), last: teamProject, nth: 2, asks: func(t *testing.T, c lossCopy) func() error {
			_, grant := grantOf(t, c.Machine, c.session, c.key, "read both", "PRIV_KEY", "TEAM_TOKEN")
			return c.values(t, grant, c.session, "PRIV_KEY")
		}, want: ErrGrantNotLive},
		{name: "a release after the person became limited", loss: limited, last: privProject, nth: 2, asks: func(t *testing.T, c lossCopy) func() error {
			return c.values(t, granted(t, c), c.session, "PRIV_KEY")
		}, want: ErrGrantNotLive},
		{name: "an approval after a lost project", loss: losesPRIV(insider), last: insider, nth: 1, asks: func(t *testing.T, c lossCopy) func() error {
			return c.decides(t, *c.waiting(t, "PRIV-3: rotate the key").RecordID, insider, true)
		}, want: pgx.ErrNoRows},
		{name: "a revoke by an approver after a lost project", loss: losesPRIV(insider), last: insider, nth: 1, asks: func(t *testing.T, c lossCopy) func() error {
			return c.revokes(t, grantList.row(t, c.Machine, "pod-loss-grant", "PRIV-3: rotate the key"), insider)
		}, want: pgx.ErrNoRows},
		{name: "a revoke that cannot tell the member kind after a lost project", loss: losesPRIV(insider), last: insider, nth: 1, asks: func(t *testing.T, c lossCopy) func() error {
			c.dispatch.SetMemberKind(insider, "unheard of")
			return c.revokes(t, grantList.row(t, c.Machine, "pod-loss-grant", "PRIV-3: rotate the key"), insider)
		}, want: pgx.ErrNoRows},
		{name: "a dismissal that cannot tell the member kind after a lost project", loss: losesPRIV(insider), last: insider, nth: 1, asks: func(t *testing.T, c lossCopy) func() error {
			c.dispatch.SetMemberKind(insider, "unheard of")
			return c.dismisses(t, "PRIV-3: rotate the key", insider)
		}, want: pgx.ErrNoRows},
		{name: "a dismissal after a lost project", loss: losesPRIV(insider), last: insider, nth: 1, asks: func(t *testing.T, c lossCopy) func() error {
			return c.dismisses(t, "PRIV-3: rotate the key", insider)
		}, want: pgx.ErrNoRows},
		{name: "a request after the person became limited", loss: limited, last: privProject, nth: 2, asks: func(t *testing.T, c lossCopy) func() error {
			return c.asks(t, c.session, c.key, "PRIV_KEY")
		}, want: errNoGrant},
		{name: "an airlock connection after the person became limited", proxied: true, loss: limited, last: privProject, nth: 2, asks: func(t *testing.T, c lossCopy) func() error {
			return c.connects(t, granted(t, c), c.session, "PRIV_KEY")
		}, want: ErrGrantNotLive},
		{name: "the grants for the airlock after the person became limited", proxied: true, loss: limited, last: privProject, nth: 2, asks: func(t *testing.T, c lossCopy) func() error {
			c.connects(t, granted(t, c), c.session, "PRIV_KEY")
			return c.proxies(t, c.session, "PRIV_KEY")
		}, want: ErrGrantNotLive},
		{name: "the policy for the judge after the person became limited", loss: limited, last: privProject, nth: 2, asks: func(t *testing.T, c lossCopy) func() error {
			return c.judges(t, c.session, "PRIV_KEY")
		}, want: errNoGrant},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newLossCopy(t, row.proxied, privateTeam(fixtureOperator), privProject, teamProject)
			ask := row.asks(t, c)
			c.restart(c.Store)
			lost := false
			var onItsWay func(left int) func()
			onItsWay = func(left int) func() {
				return func() {
					if left > 1 {
						c.dispatch.WhileOnItsWay(row.last, onItsWay(left-1))
						return
					}
					lost = true
					c.loses(t, row.loss)
				}
			}
			c.dispatch.WhileOnItsWay(row.last, onItsWay(row.nth))
			if err := ask(); !errors.Is(err, row.want) {
				t.Errorf("the decision that the loss overtook = %v; want %v", err, row.want)
			}
			if !lost {
				t.Errorf("the decision asked fewer than %d questions about %s, so no loss came", row.nth, row.last)
			}
		})
	}
}

// shortened is the context of a request whose deadline a test moves while the request runs.
type shortened struct {
	context.Context
	deadline atomic.Pointer[time.Time]
}

func (c *shortened) Deadline() (time.Time, bool) {
	if at := c.deadline.Load(); at != nil {
		return *at, true
	}
	return c.Context.Deadline()
}

// TestARevokeWithNoTimeToAskAgainGoesByNoAnswerFromBeforeTheLoss is a revoke whose person loses the
// project while the answer to its second question is on its way. Dispatch then answers nothing more, and the
// time for its answers is over. So the revoke goes by the stored answers, and the one from before the loss
// showed the person the project.
func TestARevokeWithNoTimeToAskAgainGoesByNoAnswerFromBeforeTheLoss(t *testing.T) {
	t.Parallel()
	c := newLossCopy(t, false, publicTeam)
	grant := grantList.row(t, c.Machine, "pod-loss-grant", "PRIV-3: rotate the key")
	keepProject(t, c.Store, insider, privProject, projectaccess.VisibilityPrivate)
	ctx := &shortened{Context: t.Context()}
	c.dispatch.WhileOnItsWay(insider, func() {
		c.loses(t, wire.AccessLoss{Person: insider, Project: privProject})
		c.dispatch.SetStall(24 * time.Hour)
		ctx.deadline.Store(new(time.Now().Add(revokeReadReserve)))
	})
	err := c.RevokeByApprover(ctx, grant, insider, record.HumanActor(insider))
	if _, asked := ctx.Deadline(); !asked || !errors.Is(err, ErrProjectAccessUnavailable) {
		t.Errorf("the revoke that the loss overtook = %v, asked its second question %v; want ErrProjectAccessUnavailable", err, asked)
	}
	requireGrantLive(t, c.Machine, grant)
}

// TestALossWhileAListIsBuilt is a list that remembers the answer about one row's project when the person
// loses it, while the answer about another row's is on its way. That list judges its rows by the counts
// from its start, and the next one leaves the row out.
func TestALossWhileAListIsBuilt(t *testing.T) {
	t.Parallel()
	for name, list := range map[string]struct {
		rows listUnderTest
		asks func(lossCopy, *testing.T, string, string) func() error
	}{"the pending list": {pendingList, lossCopy.lists}, "the grant list": {grantList, lossCopy.listsGrant}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newLossCopy(t, false, privateTeam(insider))
			ids := list.rows.seedRows(t, c.Machine, []string{"PRIV-3: rotate the key", "TEAM-3: rotate the key"})
			lost, kept := ids[0], ids[1]
			if answer, err := c.Projects.Access(t.Context(), privProject, insider); err != nil || !answer.Visible {
				t.Fatalf("Access(PRIV, %s) before the loss = %+v, %v; want the project shown", insider, answer, err)
			}
			overtaken := false
			c.dispatch.WhileOnItsWay(teamProject, func() {
				overtaken = true
				c.loses(t, wire.AccessLoss{Person: insider, Project: privProject})
			})
			if err := list.asks(c, t, kept, insider)(); err != nil || !overtaken {
				t.Fatalf("the list that the loss overtook = %v, overtaken %v; want the row that the person keeps", err, overtaken)
			}
			if err := list.asks(c, t, lost, insider)(); !errors.Is(err, errNotListed) {
				t.Errorf("the next list = %v; want the lost row left out", err)
			}
			if err := list.asks(c, t, kept, insider)(); err != nil {
				t.Errorf("the next list = %v; want the row that the person keeps", err)
			}
		})
	}
}

// TestAReleaseThatWaitedIsCheckedAgain: the airlock's read of a grant's values waits eleven seconds for
// the lock of the grant's row. It answers no value to a person who has lost the secret's project since,
// and writes no grant.used row; for another person's loss it goes through.
func TestAReleaseThatWaitedIsCheckedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, loses string
		want        error
		used        int
	}{
		{"the person loses the project", fixtureOperator, ErrGrantNotLive, 0},
		{"another person loses the project", insider, nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newLossCopy(t, true, privateTeam(fixtureOperator), privProject)
			fake := clocktest.New(time.Now())
			c.Clock = fake
			_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
			holder, err := c.Store.Pool.Begin(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(testwait.Context(t), `select 1 from grants where id = $1 for no key update`, grant); err != nil {
				t.Fatal(err)
			}
			answered := onItsOwn(func() (map[string]AirlockSecret, error) {
				values, _, err := c.AirlockValues(t.Context(), grant)
				return values, err
			})
			storetest.AwaitLockWaiters(t, c.Store.Pool, holder, 1)
			c.loses(t, wire.AccessLoss{Person: row.loses, Project: privProject})
			fake.Advance(11 * time.Second)
			if err := holder.Rollback(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "the airlock's read to answer", answered)
			if used := len(grantUsedDetails(t, c.Machine, grant)); !errors.Is(got.err, row.want) || len(got.value) != row.used || used != row.used {
				t.Fatalf("the read = %d values, %v, with %d grant.used rows; want %v, and %d of each", len(got.value), got.err, used, row.want, row.used)
			}
		})
	}
}

// loses has Dispatch answer as it does once loss has happened, and stores the loss as the other copy of the
// broker does.
func (c lossCopy) loses(t *testing.T, loss wire.AccessLoss) {
	t.Helper()
	switch {
	case loss.Limited:
		c.dispatch.SetMemberKind(loss.Person, projectaccess.MemberRestricted)
	case loss.Person == "":
		c.dispatch.SetRow(loss.Project, privateTeam(fixtureOperator))
	default:
		listed := slices.DeleteFunc([]string{fixtureOperator, insider, outsider}, func(person string) bool { return person == loss.Person })
		c.dispatch.SetRow(loss.Project, privateTeam(listed...))
	}
	loss.ID, loss.RecordedAt = uuid.NewString(), time.Now()
	if err := oauthstore.New(c.Store.Pool).EndLost(context.WithoutCancel(t.Context()), []wire.AccessLoss{loss}); err != nil {
		t.Errorf("EndLost at the other copy: %v", err)
	}
}
