package natscallout

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The accounts of two daemons held to their exchange projects: PUB's, and one whose exchange
// entry names another project, OTHER in the tests that list it.
const (
	pubDaemonAccount   = "system:serviceaccount:legion-pub:legion-daemon"
	otherDaemonAccount = "system:serviceaccount:legion-other:legion-daemon"
)

// entryPerson is the person every exchange entry in these tests acts for, unless a test names
// another (exchangeWith).
const entryPerson = "ada@example.com"

// exchangeEntry is one account's exchange entry in these tests: the person it acts for and its
// projects.
type exchangeEntry struct {
	person   string
	projects []string
}

// exchangeOf is a Deps.Exchange that gives each account entryPerson and its projects, and no
// entry to any other.
func exchangeOf(projects map[string][]string) func(string) (string, []string, bool) {
	entries := make(map[string]exchangeEntry, len(projects))
	for account, listed := range projects {
		entries[account] = exchangeEntry{person: entryPerson, projects: listed}
	}
	return exchangeWith(entries)
}

// exchangeWith is a Deps.Exchange that gives each account its entry, and no entry to any other.
func exchangeWith(entries map[string]exchangeEntry) func(string) (string, []string, bool) {
	return func(account string) (string, []string, bool) {
		entry, ok := entries[account]
		if !ok {
			return "", nil, false
		}
		return entry.person, entry.projects, true
	}
}

// dispatchAnswers is a Deps.Access and a Deps.MemberKind standing in for Dispatch: each project's
// answer, or projectaccess.ErrProjectNotFound for one it does not hold, and each person's member
// kind, counting the asks about each. As Dispatch answers, a project is visible to no person when
// it is private, and to entryPerson unless unseen names it; a person kinds does not name is a full
// member. Like K3's, its answer carries no repository. Its answer carries no AskedAt either, as a
// source that keeps no clock, unless askedAt is set, and its member kind no moment unless kindAsOf
// names the person.
type dispatchAnswers struct {
	mu       sync.Mutex
	projects map[string]bool // the projects Dispatch holds
	private  map[string]bool
	unseen   map[string]bool // private projects entryPerson cannot see
	kinds    map[string]string
	// failing fails every ask, a project's and a member kind's alike; failingFor fails the asks
	// about one project alone, and kindFailingFor the member kind of one person alone, beside the
	// others' answers.
	failing        error
	failingFor     map[string]error
	kindFailingFor map[string]error
	asked          map[string]int
	kindAsked      map[string]int
	// blockAfter is how many asks about a project, or about a person's member kind, answer at
	// once when release is set; each later ask waits until release is closed, or until its context
	// ends.
	blockAfter int
	release    chan struct{}
	// askedAt, when set, is the AskedAt each project answer carries, as projectaccess.Client
	// stamps an answer with when it asked the question.
	askedAt func() time.Time
	// kindAsOf is the moment each person's member kind rests on, as
	// projectaccess.Client.MemberKindAsOf answers it, such as the as_of of a full kind the client
	// kept and answers while Dispatch cannot be asked.
	kindAsOf map[string]time.Time
}

func (d *dispatchAnswers) access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	d.mu.Lock()
	if d.asked == nil {
		d.asked = map[string]int{}
	}
	d.asked[project]++
	asks, failing := d.asked[project], cmp.Or(d.failing, d.failingFor[project])
	held := d.projects[project]
	private, unseen := d.private[project], d.unseen[project]
	release, askedAt := d.release, d.askedAt
	d.mu.Unlock()
	if err := d.wait(ctx, release, asks); err != nil {
		return projectaccess.Answer{}, err
	}
	switch {
	case failing != nil:
		return projectaccess.Answer{}, failing
	case !held:
		return projectaccess.Answer{}, fmt.Errorf("%w: %s", projectaccess.ErrProjectNotFound, project)
	}
	answer := projectaccess.Answer{Project: project, Visibility: "public", Visible: true}
	if private {
		answer.Visibility = "private"
		answer.Visible = person == entryPerson && !unseen
	}
	if askedAt != nil {
		answer.AskedAt = askedAt()
	}
	return answer, nil
}

func (d *dispatchAnswers) memberKind(ctx context.Context, person string) (string, time.Time, error) {
	d.mu.Lock()
	if d.kindAsked == nil {
		d.kindAsked = map[string]int{}
	}
	d.kindAsked[person]++
	asks, failing := d.kindAsked[person], cmp.Or(d.failing, d.kindFailingFor[person])
	kind, named := d.kinds[person]
	release, asOf := d.release, d.kindAsOf[person]
	d.mu.Unlock()
	if err := d.wait(ctx, release, asks); err != nil {
		return "", time.Time{}, err
	}
	switch {
	case failing != nil:
		return "", time.Time{}, failing
	case !named:
		return projectaccess.MemberFull, asOf, nil
	}
	return kind, asOf, nil
}

// wait holds the asks'th ask about one question until release is closed, when release is set and
// asks is past blockAfter, or until ctx ends.
func (d *dispatchAnswers) wait(ctx context.Context, release chan struct{}, asks int) error {
	if release == nil || asks <= d.blockAfter {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-release:
		return nil
	}
}

func (d *dispatchAnswers) fail(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failing = err
}

// drop takes project out of Dispatch, which then answers ErrProjectNotFound about it.
func (d *dispatchAnswers) drop(project string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.projects, project)
}

// hide takes entryPerson off project's access list, or with hidden false puts them back on it.
func (d *dispatchAnswers) hide(project string, hidden bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unseen == nil {
		d.unseen = map[string]bool{}
	}
	d.unseen[project] = hidden
}

// setKind makes person's member kind kind.
func (d *dispatchAnswers) setKind(person, kind string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kinds == nil {
		d.kinds = map[string]string{}
	}
	d.kinds[person] = kind
}

// failKindOf fails the asks about person's member kind with err, or with nil answers them again.
func (d *dispatchAnswers) failKindOf(person string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kindFailingFor == nil {
		d.kindFailingFor = map[string]error{}
	}
	d.kindFailingFor[person] = err
}

// failFor fails the asks about project with err, or with nil answers them again.
func (d *dispatchAnswers) failFor(project string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failingFor == nil {
		d.failingFor = map[string]error{}
	}
	d.failingFor[project] = err
}

// dateKindOf makes asOf the moment person's member kind rests on, or with the zero time gives it
// none again.
func (d *dispatchAnswers) dateKindOf(person string, asOf time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kindAsOf == nil {
		d.kindAsOf = map[string]time.Time{}
	}
	d.kindAsOf[person] = asOf
}

// asks is how many asks about each project and about each person's member kind Dispatch has had.
func (d *dispatchAnswers) asks() (projects, kinds map[string]int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.asked), maps.Clone(d.kindAsked)
}

// heldDeps are Deps whose ServiceToken verifies tokens, whose exchange list is exchange (each
// entry acting for entryPerson), and whose Dispatch is dispatch, with one refresh over every
// project and person services can name made, as Start's first refresh is.
func heldDeps(t *testing.T, tokens map[string]platformToken, exchange map[string][]string, dispatch *dispatchAnswers, services []config.NATSService) Deps {
	t.Helper()
	return refreshedDeps(t, Deps{ServiceToken: serviceTokens(tokens), Exchange: exchangeOf(exchange), Access: dispatch.access, MemberKind: dispatch.memberKind}, services)
}

// refreshedDeps is deps with its held answers made for services and one refresh of them made.
func refreshedDeps(t *testing.T, deps Deps, services []config.NATSService) Deps {
	t.Helper()
	deps.held = newHeldAccess(deps, services)
	require.NotNil(t, deps.held, "no service entry names a project to ask Dispatch about")
	deps.held.refresh(t.Context())
	return deps
}

// heldClock is a clock a test passes as Deps.Now so it can age answers to
// projectaccess.KeptAnswerTTL without waiting.
type heldClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *heldClock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *heldClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// known reports whether a refresh has answered whether person may see project: false on a nil
// heldAccess.
func (h *heldAccess) known(project, person string) bool {
	if h == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.answers[heldKey{project: project, person: person}]
	return ok
}

// withAccessRefresh runs the rest of the test with the service asking Dispatch again every
// refresh.
func withAccessRefresh(t *testing.T, refresh time.Duration) {
	t.Helper()
	was := accessRefresh
	accessRefresh = refresh
	t.Cleanup(func() { accessRefresh = was })
}

// requireRefused requires err to be a refusal under label whose reason begins reason.
func requireRefused(t *testing.T, err error, label, reason string) {
	t.Helper()
	var refused *Refusal
	require.True(t, errors.As(err, &refused), "the connection was not refused: %v", err)
	require.Equal(t, label, refused.Label, "%s", refused.Reason)
	require.True(t, strings.HasPrefix(refused.Reason, reason), "%q does not begin %q", refused.Reason, reason)
}

// The auth service holds a daemon entry written with "-" to the projects its account's exchange
// entry lists (c-held-daemon-admission): a daemon whose entry lists PRIV, for a person Dispatch
// answers sees PRIV and is a full member, is admitted as daemon/<account> with the daemon's grant
// held to PRIV (natsgrant.WithinProjects). Every other held daemon is refused under its own label
// and naming its cause, in scopeGrant's order. A decision reads only the answers the service holds:
// a stub of Dispatch counts no ask while every decision of the test runs. Once Dispatch stops
// answering, the answer held about PRIV is used until it is projectaccess.KeptAnswerTTL old, its
// age running from the AskedAt the Dispatch client stamped it with, while the person's member kind
// the client kept is still younger, and the daemon is then refused as for a project with no answer
// (project_access_unknown), until Dispatch answers again.
// A daemon entry written with "*" is answered natsgrant.DaemonAnswer of its account, and an edge
// listener's entry is refused at connect.
//
// The negative controls, each run by hand: answer the held entry with natsgrant.Daemon() whole
// (the admitted row fails on the grant); admit an account no exchange entry lists (its row fails,
// admitted); ask Dispatch inside a decision (the stub row fails, naming the asks); and use a held
// answer whatever its age, or age it from the end of its refresh in place of its AskedAt (the aged
// row fails, admitted at the bound).
func TestTheAuthServiceHoldsADaemonToItsExchangeProjects(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const (
		heldAccount              = "system:serviceaccount:legion-priv:legion-daemon"
		unlistedAccount          = "system:serviceaccount:legion-unlisted:legion-daemon"
		noProjectAccount         = "system:serviceaccount:legion-none:legion-daemon"
		noPersonAccount          = "system:serviceaccount:legion-job:legion-daemon"
		limitedAccount           = "system:serviceaccount:legion-limited:legion-daemon"
		kindUnansweredAccount    = "system:serviceaccount:legion-kindless:legion-daemon"
		kindUnknownAccount       = "system:serviceaccount:legion-odd:legion-daemon"
		projectUnansweredAccount = "system:serviceaccount:legion-slow:legion-daemon"
		notFoundAccount          = "system:serviceaccount:legion-gone:legion-daemon"
		unseenAccount            = "system:serviceaccount:legion-hidden:legion-daemon"
		unholdableAccount        = "system:serviceaccount:legion-lower:legion-daemon"
		wholeAccount             = "system:serviceaccount:legion-whole:legion-daemon"
		edgeListenerAccount      = "system:serviceaccount:legion-edge:edge-listener"
		limitedPerson            = "lin@example.com"
		kindlessPerson           = "kim@example.com"
		oddPerson                = "odo@example.com"
	)
	var text []string
	for _, account := range []string{heldAccount, unlistedAccount, noProjectAccount, noPersonAccount, limitedAccount,
		kindUnansweredAccount, kindUnknownAccount, projectUnansweredAccount, notFoundAccount, unseenAccount, unholdableAccount} {
		text = append(text, "daemon/-/-="+account)
	}
	text = append(text, "daemon/-/*="+wholeAccount, "edge-listener/edge-a/PRIV="+edgeListenerAccount)
	services, err := config.ParseNATSServices(strings.Join(text, " "))
	require.NoError(t, err)
	tokens := map[string]platformToken{}
	for _, entry := range services {
		tokens[entry.Account.Address] = platformToken{account: entry.Account.Address, issued: now, expiry: now.Add(time.Hour)}
	}
	exchange := exchangeWith(map[string]exchangeEntry{
		heldAccount:              {person: entryPerson, projects: []string{"PRIV"}},
		noProjectAccount:         {person: entryPerson},
		noPersonAccount:          {projects: []string{"PRIV"}},
		limitedAccount:           {person: limitedPerson, projects: []string{"PRIV"}},
		kindUnansweredAccount:    {person: kindlessPerson, projects: []string{"PRIV"}},
		kindUnknownAccount:       {person: oddPerson, projects: []string{"PRIV"}},
		projectUnansweredAccount: {person: entryPerson, projects: []string{"PRIV", "SLOW"}},
		notFoundAccount:          {person: entryPerson, projects: []string{"PRIV", "GONE"}},
		unseenAccount:            {person: entryPerson, projects: []string{"PRIV", "HIDDEN"}},
		unholdableAccount:        {person: entryPerson, projects: []string{"priv"}},
		wholeAccount:             {person: entryPerson, projects: []string{"PRIV"}},
		edgeListenerAccount:      {person: entryPerson, projects: []string{"PRIV"}},
	})
	dispatch := &dispatchAnswers{
		projects:       map[string]bool{"PRIV": true, "SLOW": true, "HIDDEN": true, "priv": true},
		private:        map[string]bool{"PRIV": true, "HIDDEN": true},
		unseen:         map[string]bool{"HIDDEN": true},
		kinds:          map[string]string{limitedPerson: projectaccess.MemberRestricted},
		failingFor:     map[string]error{"SLOW": errors.New(`projectaccess: dispatch answered /api/v1/access/projects/SLOW 500 with the code ""`)},
		kindFailingFor: map[string]error{kindlessPerson: errors.New("projectaccess: ask dispatch: EOF"), oddPerson: fmt.Errorf("%w: %q for %s", projectaccess.ErrUnknownMemberKind, "guest", oddPerson)},
	}
	deps := refreshedDeps(t, Deps{ServiceToken: serviceTokens(tokens), Exchange: exchange, Access: dispatch.access, MemberKind: dispatch.memberKind}, services)
	decide := func(t *testing.T, account string) (Decision, error) {
		t.Helper()
		return Decide(t.Context(), deps, services, serviceRequest(account))
	}

	t.Run("a daemon whose person sees PRIV and is a full member is held to PRIV", func(t *testing.T) {
		decision, err := decide(t, heldAccount)
		require.NoError(t, err)
		want, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PRIV"}, heldAccount, "")
		require.NoError(t, err)
		require.Equal(t, Decision{Name: "daemon/" + heldAccount, Grant: want, Expires: now.Add(time.Hour)}, decision)
	})
	for _, row := range []struct {
		name, account, label, reason string
	}{
		{"no exchange entry", unlistedAccount, labelNoExchangeEntry, "account has no exchange entry: " + unlistedAccount},
		{"an entry naming no project", noProjectAccount, labelNoProjects, "account's exchange entry names no project to hold it to: " + noProjectAccount},
		{"an entry naming no person", noPersonAccount, labelNoPerson, "account's exchange entry names no person whose access could hold it: " + noPersonAccount},
		{"a limited member", limitedAccount, labelLimitedMember, "account's person is a limited member, and a daemon's public consumers carry every public project's events: service daemon/" + limitedAccount},
		{"a member kind not answered", kindUnansweredAccount, labelMemberKindUnknown, "member kind of the account's person not yet known: service daemon/" + kindUnansweredAccount},
		{"a member kind the broker does not know", kindUnknownAccount, labelMemberKindUnknown, "member kind of the account's person is one this broker does not know: service daemon/" + kindUnknownAccount},
		{"a project not answered", projectUnansweredAccount, labelProjectAccessUnknown, "project access not yet known: SLOW"},
		{"a project not found", notFoundAccount, labelProjectNotFound, "project not found: GONE"},
		{"a project the person does not see", unseenAccount, labelProjectNotVisible, "project not visible to the account's person: HIDDEN"},
		{"a grant WithinProjects cannot hold", unholdableAccount, labelGrantNotHoldable, "grant cannot be held to its projects: service daemon/" + unholdableAccount + ": "},
		{"an edge listener", edgeListenerAccount, labelEdgeListener, "edge listener refused: no grant serves an edge listener: service edge-listener/edge-a"},
	} {
		t.Run("refused: "+row.name, func(t *testing.T) {
			decision, err := decide(t, row.account)
			require.Error(t, err, "admitted: %+v", decision)
			requireRefused(t, err, row.label, row.reason)
		})
	}
	t.Run("refused: Dispatch refusing the broker's token", func(t *testing.T) {
		refusing := &dispatchAnswers{projects: map[string]bool{"PRIV": true}, private: map[string]bool{"PRIV": true}}
		heldServices := []config.NATSService{services[0]}
		refused := refreshedDeps(t, Deps{ServiceToken: serviceTokens(tokens), Exchange: exchange, Access: refusing.access, MemberKind: refusing.memberKind}, heldServices)
		_, err := Decide(t.Context(), refused, heldServices, serviceRequest(heldAccount))
		require.NoError(t, err, "the daemon was refused before Dispatch refused the broker's token")
		refusing.fail(fmt.Errorf("%w: dispatch answered /api/v1/access/projects/PRIV 401", dispatchread.ErrBrokerRefused))
		refused.held.refresh(t.Context())
		_, err = Decide(t.Context(), refused, heldServices, serviceRequest(heldAccount))
		requireRefused(t, err, labelAccessRefused, "Dispatch refuses the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE), so what the account's person may see is not known: service daemon/"+heldAccount)
	})
	t.Run("refused once the answer held about PRIV is older than projectaccess.KeptAnswerTTL", func(t *testing.T) {
		// The Dispatch client answers PRIV's question from its cache (projectaccess.CacheTTL), where
		// it kept the answer ten seconds before the refresh asked, and stamps it with that AskedAt.
		clock := &heldClock{at: now}
		answering := &dispatchAnswers{
			projects: map[string]bool{"PRIV": true}, private: map[string]bool{"PRIV": true},
			askedAt: func() time.Time { return clock.read().Add(-10 * time.Second) },
		}
		heldServices := []config.NATSService{services[0]}
		aged := refreshedDeps(t, Deps{
			ServiceToken: serviceTokens(tokens), Exchange: exchange,
			Access: answering.access, MemberKind: answering.memberKind, Now: clock.read,
		}, heldServices)
		decideAged := func() error {
			_, err := Decide(t.Context(), aged, heldServices, serviceRequest(heldAccount))
			return err
		}
		require.NoError(t, decideAged(), "the daemon was refused while Dispatch answered")

		// Dispatch stops answering. Its last answer about PRIV is held, and the Dispatch client
		// answers the person's member kind from the full kind it kept, dated by the as_of Dispatch
		// gave it in the refresh just made (projectaccess.Client.MemberKindAsOf), after the client
		// asked about PRIV: PRIV's answer reaches the bound first.
		answering.failFor("PRIV", errors.New("dial tcp: connection refused"))
		answering.dateKindOf(entryPerson, now)
		clock.advance(projectaccess.KeptAnswerTTL - 10*time.Second - time.Nanosecond)
		aged.held.refresh(t.Context())
		require.NoError(t, decideAged(), "the daemon was refused a nanosecond before the answer held about PRIV was %s old", projectaccess.KeptAnswerTTL)
		clock.advance(time.Nanosecond)
		requireRefused(t, decideAged(), labelProjectAccessUnknown, "project access no longer known: the answer held about PRIV is older than "+projectaccess.KeptAnswerTTL.String()+" and Dispatch has not answered since")

		answering.failFor("PRIV", nil)
		answering.dateKindOf(entryPerson, time.Time{})
		aged.held.refresh(t.Context())
		require.NoError(t, decideAged(), "the daemon was refused once Dispatch answered again")
	})
	for _, row := range []struct {
		name string
		deps Deps
	}{
		{"no Access wired", Deps{ServiceToken: serviceTokens(tokens), Exchange: exchange, MemberKind: dispatch.memberKind}},
		{"no MemberKind wired", Deps{ServiceToken: serviceTokens(tokens), Exchange: exchange, Access: dispatch.access}},
		{"no Exchange wired", Deps{ServiceToken: serviceTokens(tokens), Access: dispatch.access, MemberKind: dispatch.memberKind}},
	} {
		t.Run("refused: "+row.name, func(t *testing.T) {
			row.deps.held = newHeldAccess(row.deps, services)
			require.Nil(t, row.deps.held, "the service holds answers it cannot read")
			_, err := Decide(t.Context(), row.deps, services, serviceRequest(heldAccount))
			requireRefused(t, err, labelHeldToProjects, "held to exchange projects, which this broker cannot read: service daemon/"+heldAccount)
		})
	}
	t.Run("a daemon written with * gets its kind's answer whole", func(t *testing.T) {
		decision, err := decide(t, wholeAccount)
		require.NoError(t, err)
		require.Equal(t, Decision{Name: "daemon/" + wholeAccount, Grant: natsgrant.DaemonAnswer(wholeAccount), Expires: now.Add(time.Hour)}, decision)
		require.Contains(t, decision.Grant.Subscribe, natsgrant.InboxPrefix(wholeAccount)+".>")
		require.NotContains(t, decision.Grant.Subscribe, nats.InboxPrefix+">")
	})
	t.Run("a stub of Dispatch counts no ask while the decisions run", func(t *testing.T) {
		projectsBefore, kindsBefore := dispatch.asks()
		require.NotEmpty(t, projectsBefore, "the refresh asked Dispatch about no project")
		require.NotEmpty(t, kindsBefore, "the refresh asked Dispatch no member kind")
		for _, entry := range services {
			_, _ = decide(t, entry.Account.Address)
		}
		projectsAfter, kindsAfter := dispatch.asks()
		require.Equal(t, projectsBefore, projectsAfter, "a decision asked Dispatch about a project")
		require.Equal(t, kindsBefore, kindsAfter, "a decision asked Dispatch a member kind")
	})
}

// A held daemon's connection named for one generation of one of its consumers,
// legion-go-PUB-<kind>/<generation> (natsgrant.DaemonGenerationConnection), is granted exactly that
// fresh name beside its fixed ones: the scope carries the connection's name (Request.Name), read
// from the CONNECT and so read again at each reconnect. One named for a generation of a Dispatch
// consumer's probe is granted that probe's create alone. A name with no generation, one of another
// project's consumer, and the daemon's ordinary name get the held grant alone. The control is the
// held grant on no connection, which grants no fresh name, so the rows can tell the two apart.
func TestAHeldDaemonConnectionNamedForAGenerationGetsThatNameAlone(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}}
	tokens := map[string]platformToken{"pub-daemon-token": {account: pubDaemonAccount, issued: now, expiry: now.Add(time.Hour)}}
	exchange := map[string][]string{pubDaemonAccount: {"PUB"}}
	dispatch := &dispatchAnswers{projects: map[string]bool{"PUB": true}}
	deps := heldDeps(t, tokens, exchange, dispatch, services)
	const (
		fresh      = "legion-go-PUB-github~RFuDfoOI3HLgXUdIZvZnZx"
		freshProbe = "legion-go-PUB-dispatch-probe~RFuDfoOI3HLgXUdIZvZnZx"
	)
	held, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PUB"}, pubDaemonAccount, "")
	require.NoError(t, err)
	for _, row := range []struct {
		name string
		want string
		// calls is how many entries name want: a consumer's create, info, pull and acks, or a
		// probe's create alone.
		calls int
	}{
		{name: natsgrant.DaemonGenerationConnection(fresh), want: fresh, calls: 4},
		{name: natsgrant.DaemonGenerationConnection(freshProbe), want: freshProbe, calls: 1},
		{name: "legion-go-PUB-github"},
		{name: natsgrant.DaemonGenerationConnection("legion-go-PRIV-github~RFuDfoOI3HLgXUdIZvZnZx")},
		{name: "legion-daemon PUB"},
		{name: ""},
	} {
		req := serviceRequest("pub-daemon-token")
		req.Name = row.name
		decision, err := Decide(t.Context(), deps, services, req)
		require.NoError(t, err, "named %q", row.name)
		want, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PUB"}, pubDaemonAccount, row.name)
		require.NoError(t, err)
		require.Equal(t, want, decision.Grant, "named %q", row.name)
		var named []string
		for _, entry := range decision.Grant.Publish {
			if strings.Contains(entry, "~") {
				named = append(named, entry)
			}
		}
		if row.want == "" {
			require.Equal(t, held, decision.Grant, "named %q: a name with no generation of PUB gets the held grant alone", row.name)
			require.Empty(t, named, "named %q", row.name)
			continue
		}
		require.Len(t, named, row.calls, "named %q: the generation's calls: %v", row.name, named)
		for _, entry := range named {
			require.Contains(t, entry, row.want, "named %q", row.name)
		}
	}
	generation, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PUB"}, pubDaemonAccount, natsgrant.DaemonGenerationConnection(fresh))
	require.NoError(t, err)
	require.NotEqual(t, held, generation, "control: the generation's grant differs from the held one")
}

// No admission waits on Dispatch: the service asks it at its start and every 20 s after, and a
// decision reads only the answers it holds. Before the first refresh has answered, PUB's daemon is
// refused at once, its person's member kind not yet known. Dispatch here answers its first ask
// about PUB and about the person's member kind at once and holds every later one until the test
// releases it. With a second ask of each in flight and held, PUB's daemon is decided, admitted on
// the first answers, and Dispatch was asked no more. The control reads Access or MemberKind inside
// the decision: the decision waits on the held ask, and the test fails naming the decision that
// did not return.
func TestAnAdmissionNeverWaitsOnDispatch(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}}
	tokens := map[string]platformToken{"pub-daemon-token": {account: pubDaemonAccount, issued: now, expiry: now.Add(time.Hour)}}
	release := make(chan struct{})
	dispatch := &dispatchAnswers{projects: map[string]bool{"PUB": true}, blockAfter: 1, release: release}
	deps := Deps{
		ServiceToken: serviceTokens(tokens), Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"PUB"}}),
		Access: dispatch.access, MemberKind: dispatch.memberKind,
	}
	deps.held = newHeldAccess(deps, services)
	require.NotNil(t, deps.held)
	_, err := Decide(t.Context(), deps, services, serviceRequest("pub-daemon-token"))
	requireRefused(t, err, labelMemberKindUnknown, "member kind of the account's person not yet known")

	asks, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	go deps.held.refresh(asks)
	testwait.Eventually(t, "the first answers about PUB and its person held", func() bool {
		deps.held.mu.RLock()
		_, kind := deps.held.kinds[entryPerson]
		deps.held.mu.RUnlock()
		return kind && deps.held.known("PUB", entryPerson)
	})
	go deps.held.refresh(asks) // its asks wait on release
	asked := func() (int, int) {
		projects, kinds := dispatch.asks()
		return projects["PUB"], kinds[entryPerson]
	}
	testwait.Eventually(t, "a second ask about PUB and about its person in flight", func() bool {
		project, kind := asked()
		return project >= 2 && kind >= 2
	})

	type result struct {
		decision Decision
		err      error
	}
	decided := make(chan result, 1)
	go func() {
		decision, err := Decide(t.Context(), deps, services, serviceRequest("pub-daemon-token"))
		decided <- result{decision, err}
	}()
	got := testwait.Receive(t, "PUB's daemon decided while Dispatch held its second asks", decided)
	project, kind := asked()
	require.Equal(t, 2, project, "the decision asked Dispatch about PUB")
	require.Equal(t, 2, kind, "the decision asked Dispatch the person's member kind")
	close(release)
	require.NoError(t, got.err)
	want, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PUB"}, pubDaemonAccount, "")
	require.NoError(t, err)
	require.Equal(t, want, got.decision.Grant)
}

// An answer once held is kept while Dispatch cannot be asked, up to projectaccess.KeptAnswerTTL,
// and the next answer replaces it. This Dispatch stamps no AskedAt, so an answer's age runs from
// the moment its refresh began less projectaccess.CacheTTL. Here PUB's daemon is admitted through a
// short outage on the answers from before it, the project's and the member kind's; once Dispatch
// answers that the entry's person no longer sees PUB, it is refused naming PUB; and once that
// person sees PUB again and Dispatch answers them a limited member, it is refused as a limited
// member. A full member again, it is admitted while Dispatch fails PUB's question until the answer
// held about PUB is KeptAnswerTTL old, refused at that age as for a project with no answer
// (project_access_unknown), and admitted once Dispatch answers about PUB again. In the same way,
// while Dispatch fails the person's member kind alone, it is refused once the kind held is
// KeptAnswerTTL old, as for a member kind with no answer (member_kind_unknown), and admitted once
// Dispatch answers it again. And while the Dispatch client answers the full kind it kept, dated by
// the kept answer's as_of (projectaccess.Client.MemberKindAsOf), it is refused member_kind_unknown
// once that as_of is KeptAnswerTTL old, though the refresh that read the kind has just run.
//
// The negative controls, each run by hand: use a held answer whatever its age, or age it from the
// end of its refresh in place of the refresh's start less CacheTTL; PUB's daemon is admitted at the
// bound, and the test fails there. Date a member kind by its refresh in place of the moment the
// read gives with it: the kept kind is admitted at its bound, and the test fails there.
func TestAHeldAnswerFollowsDispatchAndOutlivesAnOutageUpToTheBound(t *testing.T) {
	t.Parallel()
	now := time.Now()
	clock := &heldClock{at: now}
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}}
	tokens := make(map[string]platformToken, 1)
	dispatch := &dispatchAnswers{projects: map[string]bool{"PUB": true}, private: map[string]bool{"PUB": true}}
	deps := refreshedDeps(t, Deps{
		ServiceToken: serviceTokens(tokens), Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"PUB"}}),
		Access: dispatch.access, MemberKind: dispatch.memberKind, Now: clock.read,
	}, services)
	decide := func() error {
		// Each decision gets a fresh token so only the held answers age.
		issued := clock.read()
		tokens["pub-daemon-token"] = platformToken{account: pubDaemonAccount, issued: issued, expiry: issued.Add(time.Hour)}
		_, err := Decide(t.Context(), deps, services, serviceRequest("pub-daemon-token"))
		return err
	}
	outage := errors.New("dial tcp: connection refused")
	bound := projectaccess.KeptAnswerTTL.String()

	dispatch.fail(outage)
	deps.held.refresh(t.Context())
	require.NoError(t, decide(), "a short outage of Dispatch dropped an answer held about PUB or its person")

	dispatch.fail(nil)
	dispatch.hide("PUB", true)
	deps.held.refresh(t.Context())
	requireRefused(t, decide(), labelProjectNotVisible, "project not visible to the account's person: PUB")

	dispatch.hide("PUB", false)
	dispatch.setKind(entryPerson, projectaccess.MemberRestricted)
	deps.held.refresh(t.Context())
	requireRefused(t, decide(), labelLimitedMember, "account's person is a limited member")

	dispatch.setKind(entryPerson, projectaccess.MemberFull)
	deps.held.refresh(t.Context())
	require.NoError(t, decide(), "PUB's daemon was refused once its person was a full member again")

	// Dispatch fails PUB's question alone and still answers the member kind, so each refresh holds
	// the kind anew and PUB's answer, from the refresh just made, ages.
	dispatch.failFor("PUB", outage)
	clock.advance(projectaccess.KeptAnswerTTL - projectaccess.CacheTTL - time.Nanosecond)
	deps.held.refresh(t.Context())
	require.NoError(t, decide(), "PUB's daemon was refused a nanosecond before the answer held about PUB was %s old", bound)
	clock.advance(time.Nanosecond)
	requireRefused(t, decide(), labelProjectAccessUnknown, "project access no longer known: the answer held about PUB is older than "+bound+" and Dispatch has not answered since")
	dispatch.failFor("PUB", nil)
	deps.held.refresh(t.Context())
	require.NoError(t, decide(), "PUB's daemon was refused once Dispatch answered about PUB again")

	// Dispatch fails the member kind alone, so the kind from the refresh just made ages.
	dispatch.failKindOf(entryPerson, outage)
	clock.advance(projectaccess.KeptAnswerTTL - projectaccess.CacheTTL - time.Nanosecond)
	deps.held.refresh(t.Context())
	require.NoError(t, decide(), "PUB's daemon was refused a nanosecond before the member kind held was %s old", bound)
	clock.advance(time.Nanosecond)
	requireRefused(t, decide(), labelMemberKindUnknown, "member kind of the account's person no longer known: the kind held for them is older than "+bound+" and Dispatch has not answered since: service daemon/"+pubDaemonAccount)
	dispatch.failKindOf(entryPerson, nil)
	deps.held.refresh(t.Context())
	require.NoError(t, decide(), "PUB's daemon was refused once Dispatch answered the member kind again")

	// The Dispatch client answers the full kind it kept for the person, whose as_of is ten minutes
	// before the clock reads here, while Dispatch cannot be asked. Each refresh holds that kind
	// anew, aged from that as_of, not from the refresh.
	keptAsOf := clock.read().Add(-10 * time.Minute)
	dispatch.dateKindOf(entryPerson, keptAsOf)
	clock.advance(keptAsOf.Add(projectaccess.KeptAnswerTTL - time.Nanosecond).Sub(clock.read()))
	deps.held.refresh(t.Context())
	require.NoError(t, decide(), "PUB's daemon was refused a nanosecond before the kept member kind's as_of was %s old", bound)
	clock.advance(time.Nanosecond)
	deps.held.refresh(t.Context())
	requireRefused(t, decide(), labelMemberKindUnknown, "member kind of the account's person no longer known: the kind held for them is older than "+bound+" and Dispatch has not answered since: service daemon/"+pubDaemonAccount)
	dispatch.dateKindOf(entryPerson, time.Time{})
	deps.held.refresh(t.Context())
	require.NoError(t, decide(), "PUB's daemon was refused once Dispatch answered the member kind itself again")
}

// Dispatch refusing the broker's own account token (a 401 or 403, dispatchread.ErrBrokerRefused)
// is no outage to admit through: the token exchange refuses every trade that asks Dispatch then
// (oauth's refusedByDispatch), so a refresh holding that refusal refuses every held connection,
// under its own label and naming why, and the broker logs it at error once a refresh. Here
// Dispatch answers that PUB's person sees OPS and PUB, then refuses the broker's token while that
// person is off both access lists: PUB's daemon is refused, and one error line names the refusal
// for the refresh's three questions (two projects and the person's member kind). A refresh in which
// Dispatch cannot be reached at all answers no question, so it shows nothing about the token and the
// refusal stands. The next refresh answered with no refusal clears it, though OPS's question fails
// in it: PUB's daemon is admitted on PUB's new answer and on OPS's answer from before the refusal.
// The member-kind row: a refresh in which Dispatch refuses the broker's token on the member-kind
// question alone, every project answered, refuses PUB's daemon the same way, and names that
// question. The controls: keep the answers on a refusal, as on an outage, and the daemon is admitted
// after the refusal; clear the refusal on a refresh that answered nothing, and it is admitted through
// the outage; leave a refusal of the member-kind question uncounted, and the member-kind row admits.
func TestDispatchRefusingTheBrokersTokenRefusesAHeldConnection(t *testing.T) {
	t.Parallel()
	now := time.Now()
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}}
	tokens := map[string]platformToken{"pub-daemon-token": {account: pubDaemonAccount, issued: now, expiry: now.Add(time.Hour)}}
	dispatch := &dispatchAnswers{
		projects: map[string]bool{"OPS": true, "PUB": true},
		private:  map[string]bool{"OPS": true, "PUB": true},
	}
	var logged bytes.Buffer
	deps := Deps{
		ServiceToken: serviceTokens(tokens), Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"OPS", "PUB"}}),
		Access: dispatch.access, MemberKind: dispatch.memberKind,
		Log: slog.New(slog.NewTextHandler(&logged, nil)),
	}
	deps = refreshedDeps(t, deps, services)
	_, err := Decide(t.Context(), deps, services, serviceRequest("pub-daemon-token"))
	require.NoError(t, err, "PUB's daemon was refused while its person sees both of its projects")

	dispatch.hide("OPS", true)
	dispatch.hide("PUB", true)
	dispatch.fail(fmt.Errorf("%w: dispatch answered /api/v1/access/projects/PUB 403 with the code %q", dispatchread.ErrBrokerRefused, "ACCESS_ACCOUNT_REQUIRED"))
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-daemon-token"))
	requireRefused(t, err, labelAccessRefused, "Dispatch refuses the broker's own account token")
	require.Equal(t, 1, strings.Count(logged.String(), "level=ERROR"), "want one error line for the refresh's three refused questions:\n%s", logged.String())
	require.Contains(t, logged.String(), "ACCESS_ACCOUNT_REQUIRED")
	require.NotContains(t, logged.String(), "level=WARN", "a refusal of the broker's token was logged as an outage:\n%s", logged.String())

	dispatch.fail(errors.New("dial tcp: connection refused"))
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-daemon-token"))
	requireRefused(t, err, labelAccessRefused, "Dispatch refuses the broker's own account token")

	dispatch.fail(nil)
	dispatch.mu.Lock()
	dispatch.failingFor = map[string]error{"OPS": errors.New(`projectaccess: dispatch answered /api/v1/access/projects/OPS 500 with the code ""`)}
	dispatch.mu.Unlock()
	dispatch.hide("PUB", false)
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-daemon-token"))
	require.NoError(t, err, "a refresh answered with no refusal did not clear the refusal")

	logged.Reset()
	dispatch.mu.Lock()
	dispatch.failingFor = nil
	dispatch.mu.Unlock()
	dispatch.hide("OPS", false)
	dispatch.failKindOf(entryPerson, fmt.Errorf("%w: dispatch answered /api/v1/access/person 403 with the code %q", dispatchread.ErrBrokerRefused, "ACCESS_ACCOUNT_REQUIRED"))
	deps.held.refresh(t.Context())
	_, err = Decide(t.Context(), deps, services, serviceRequest("pub-daemon-token"))
	requireRefused(t, err, labelAccessRefused, "Dispatch refuses the broker's own account token")
	require.Equal(t, 1, strings.Count(logged.String(), "level=ERROR"), "want one error line for the refused member-kind question:\n%s", logged.String())
	require.Contains(t, logged.String(), "member kind of "+entryPerson)
}

// The service asks Dispatch again every accessRefresh on its own (heldAccess.run, which Start
// runs), the one thing that bounds how old a held answer is, so an answer changed at Dispatch
// reaches a decision with no ask the test makes. With the re-ask every 100 ms, PUB's daemon is
// admitted through the hub on Start's first refresh; then PUB's person is taken off its access
// list at Dispatch, and within seconds the daemon's connection is refused, naming PUB as one its
// person cannot see; then the person is put back and Dispatch answers them a limited member, and
// within seconds the connection is refused as a limited member's. The control asks once at Start
// and never again: the daemon is admitted on that first answer for the whole wait. The refusals'
// reasons are read from the line the replica writes as it closes, which holds each refusal
// label's first detail (reportWhileRunning).
func TestTheServiceAsksDispatchAgainOnItsOwn(t *testing.T) {
	// Not parallel: withAccessRefresh changes accessRefresh, a package variable the service reads.
	withAccessRefresh(t, 100*time.Millisecond)
	now := time.Now()
	services := []config.NATSService{{Kind: config.NATSDaemon, Account: inCluster(pubDaemonAccount)}}
	tokens := map[string]platformToken{"pub-daemon-token": {account: pubDaemonAccount, issued: now, expiry: now.Add(time.Hour)}}
	dispatch := &dispatchAnswers{projects: map[string]bool{"PUB": true}, private: map[string]bool{"PUB": true}}
	log := &logtest.Buffer{}
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	service := startServiceOf(t, url, keys, services, Deps{
		ServiceToken: serviceTokens(tokens), Exchange: exchangeOf(map[string][]string{pubDaemonAccount: {"PUB"}}),
		Access: dispatch.access, MemberKind: dispatch.memberKind,
		Log: slog.New(slog.NewTextHandler(log, nil)),
	})
	connect := func() error {
		nc, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, "pub-daemon-token"), nats.NoReconnect())
		if err == nil {
			nc.Close()
		}
		return err
	}
	require.NoError(t, connect(), "the hub did not admit PUB's daemon on the first answers")

	dispatch.hide("PUB", true)
	testwait.Until(t, "the service to ask Dispatch again and refuse PUB's daemon", func() (error, bool) {
		err := connect()
		return err, errors.Is(err, nats.ErrAuthorization)
	})
	dispatch.hide("PUB", false)
	testwait.Until(t, "the service to ask Dispatch again and admit PUB's daemon", func() (error, bool) {
		err := connect()
		return err, err == nil
	})
	dispatch.setKind(entryPerson, projectaccess.MemberRestricted)
	testwait.Until(t, "the service to ask Dispatch the member kind again and refuse PUB's daemon", func() (error, bool) {
		err := connect()
		return err, errors.Is(err, nats.ErrAuthorization)
	})
	service.Close()
	require.Contains(t, log.String(), "project not visible to the account's person: PUB", "the refusal was not the changed answer's:\n%s", log.String())
	require.Contains(t, log.String(), "account's person is a limited member", "the refusal was not the changed member kind's:\n%s", log.String())
}
