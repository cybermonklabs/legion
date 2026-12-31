package requests

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// newProject is a project that Dispatch does not hold until a test makes it.
const newProject = "NEWP"

// errNoGrant and errNotListed are a request that is not granted and a row that a list leaves out.
var (
	errNoGrant   = errors.New("no grant")
	errNotListed = errors.New("not listed")
)

// lossCopy is the copy of the broker that is not told of the loss.
type lossCopy struct {
	*Machine
	session string
	key     *ecdsa.PrivateKey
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
	releases := func(t *testing.T, c lossCopy) lossAsks {
		_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
		session, other := c.sessionOf(t, insider, "PRIV_KEY", privProject)
		return lossAsks{lost: c.values(t, grant, c.session, "PRIV_KEY"), others: c.values(t, other, session, "PRIV_KEY"), want: ErrGrantNotLive}
	}
	asks := func(t *testing.T, c lossCopy) lossAsks {
		session, key := newEnrollment(t, c.Store, "session", "loss-asks-"+t.Name(), new(insider), nil)
		nameProjects(t, c.Machine, session, privProject)
		return lossAsks{lost: c.asks(t, c.session, c.key, "PRIV_KEY"), others: c.asks(t, session, key, "PRIV_KEY"), want: errNoGrant}
	}
	connects := func(t *testing.T, c lossCopy) lossAsks {
		_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
		session, other := c.sessionOf(t, insider, "PRIV_KEY", privProject)
		return lossAsks{lost: c.connects(t, grant, c.session, "PRIV_KEY"), others: c.connects(t, other, session, "PRIV_KEY"), want: ErrGrantNotLive}
	}
	proxied := func(t *testing.T, c lossCopy) lossAsks {
		_, grant := grantOf(t, c.Machine, c.session, c.key, "read it", "PRIV_KEY")
		session, other := c.sessionOf(t, insider, "PRIV_KEY", privProject)
		c.connects(t, grant, c.session, "PRIV_KEY")
		c.connects(t, other, session, "PRIV_KEY")
		grants := func(session string) func() error {
			return func() error {
				held, err := c.ProxyGrantsOfEnrollment(t.Context(), session, "", []string{"PRIV_KEY"})
				if err == nil && len(held) == 0 {
					return errNoGrant
				}
				return err
			}
		}
		return lossAsks{lost: grants(c.session), others: grants(session), want: errNoGrant}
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
		judges := func(session string) func() error {
			return func() error {
				decision, _, _, err := c.JudgePolicy(t.Context(), session, "PRIV_KEY")
				if err == nil && decision.Outcome == policy.Deny {
					return errNoGrant
				}
				return err
			}
		}
		return lossAsks{lost: judges(c.session), others: judges(session), want: errNoGrant}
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
		{name: "the grants for the airlock after a lost project", proxied: true, loss: losesPRIV(fixtureOperator), asks: proxied},
		{name: "the grants for the airlock after the person became limited", proxied: true, loss: limited(fixtureOperator), asks: proxied},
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
			revokes := func(person string) func() error {
				return func() error { return c.RevokeByApprover(t.Context(), id, person, record.HumanActor(person)) }
			}
			return lossAsks{
				before: []func() error{c.listsGrant(t, id, insider), c.listsGrant(t, id, outsider)},
				lost:   revokes(insider), others: revokes(outsider), want: ErrNotApprover,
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
			var rules proxyrules.Rules
			if row.proxied {
				rules = bound(rule("PRIV_KEY", "example"))
			}
			m, session, key, dispatch := newProjectFixture(t, rules, publicTeam)
			dispatch.SetRow(privProject, projectaccesstest.Row{Visibility: "private", Owner: otherPerson, Listed: []string{fixtureOperator, insider, outsider}})
			nameProjects(t, m, session, privProject)
			m.Projects = newKeptProcess(dispatch, m.Store).client
			asks := row.asks(t, lossCopy{Machine: m, session: session, key: key})
			remembered := asks.before == nil
			if remembered {
				asks.before = []func() error{asks.lost, asks.others}
			}
			for i, before := range asks.before {
				if err := before(); err != nil {
					t.Fatalf("before the loss, look %d = %v; want nil", i, err)
				}
			}
			asked := dispatch.Calls()
			for i, before := range asks.before {
				if err := before(); err != nil {
					t.Fatalf("before the loss, look %d again = %v; want nil", i, err)
				}
			}
			if calls := dispatch.Calls(); calls != asked {
				t.Fatalf("Dispatch was asked %d times again before the loss, so the copy does not answer from its memory", calls-asked)
			}

			loses(t, dispatch, row.loss)
			row.loss.ID, row.loss.RecordedAt = uuid.NewString(), time.Now()
			if err := oauthstore.New(m.Store.Pool).EndLost(t.Context(), []wire.AccessLoss{row.loss}); err != nil {
				t.Fatalf("EndLost at the other copy: %v", err)
			}
			if err := asks.lost(); !errors.Is(err, asks.want) {
				t.Fatalf("after the loss = %v; want %v", err, asks.want)
			}
			asked = dispatch.Calls()
			if err := asks.others(); err != nil {
				t.Errorf("somebody who lost nothing = %v; want nil", err)
			}
			if calls := dispatch.Calls(); remembered && row.loss.Person != "" && calls != asked {
				t.Errorf("Dispatch was asked %d times about somebody who lost nothing; want 0, since the copy remembers the answers", calls-asked)
			}
		})
	}
}

// loses has dispatch answer as it does once loss has happened.
func loses(t *testing.T, dispatch *projectaccesstest.Server, loss wire.AccessLoss) {
	t.Helper()
	switch {
	case loss.Limited:
		dispatch.SetMemberKind(loss.Person, projectaccess.MemberRestricted)
	case loss.Person == "":
		dispatch.SetRow(loss.Project, privateTeam(fixtureOperator))
	default:
		listed := slices.DeleteFunc([]string{fixtureOperator, insider, outsider}, func(person string) bool { return person == loss.Person })
		dispatch.SetRow(loss.Project, privateTeam(listed...))
	}
}
