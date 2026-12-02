package natscallout

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/natsgrant"
)

// scopeGrant is grant, entry's kind's grant (serviceGrant, or the operator's answer of the hold's
// phase), held to the projects entry may reach. In this order:
//
// An edge listener's entry is refused: no grant serves an edge listener. Its grant kept the
// listener's consumer calls, which take any filter, so no hold could narrow it.
//
// An entry written with "*" takes its grant whole: its kind's answer, held to no project.
//
// A daemon entry written with "-" is held to the projects the broker's own exchange list gives its
// account (Deps.Exchange), the one list that also decides the projects of a token minted for that
// account, and to what the token exchange holds that token to: the person its exchange entry acts
// for must see each project, as projectaccess.Visible requires before a mint. A connection and that
// account's token agree because both read that list and the Dispatch client's answers about it, and
// because the service counts an answer as none once it is projectaccess.KeptAnswerTTL old, the
// bound past which the token exchange serves no answer the client kept while Dispatch cannot be
// asked, and reckons an answer's age as never less than it is (heldAccess): through an outage of
// Dispatch the connection is refused no later than the token.
// The grant is natsgrant.WithinProjects of the daemon's grant (natsgrant.Daemon) for those projects
// and the account: exactly the consumers of each project's table, the private form of each project
// and no other's, and the account's own reply prefix. It is refused, each cause under its own label
// and naming it, in this order: no Exchange, Access or MemberKind wired (held_to_projects); an
// account no exchange entry lists (no_exchange_entry); an entry that names no project
// (no_exchange_projects); an entry that names no person, a job account's (no_exchange_person);
// Dispatch refusing the broker's own account token, with which every member kind and project
// answer is asked, until Dispatch answers a question asked after the refusal was seen
// (project_access_refused); a person whose member kind no refresh has answered, whose answer is
// projectaccess.KeptAnswerTTL old or more, or answered as a kind the broker does not know
// (member_kind_unknown); a limited member, projectaccess.MemberRestricted, since the table's public
// filters carry every public project's events (limited_member); a project no refresh has answered
// yet, or whose answer is projectaccess.KeptAnswerTTL old or more (project_access_unknown); one
// Dispatch does not hold (project_not_found); one the person cannot see (project_not_visible); and
// a grant WithinProjects cannot hold (grant_not_holdable). Each answer is the one Dispatch last
// gave (heldAccess): Dispatch is never asked inside a decision, which reads only the answers the
// service holds.
//
// The grant is held on connection too, the CONNECT's name (Request.Name): a daemon connection
// named for one generation of one of those consumers, or of a Dispatch consumer's probe
// (natsgrant.DaemonGenerationConnection), with or without the daemon's one build token after it
// (legion@<commit>), is granted that one fresh name beside the fixed ones.
// So a held daemon's token can create one durable for each connection it names for a new
// generation, with no bound here: the grant bounds a connection, not a daemon, and the durables
// outlive their connections. Every tenant shares ENVOY_NOTIFICATIONS's max_consumers of 24000
// (internal/bus, streamMaxConsumers), at which the listener refuses every new session. So no
// deployment lists a daemon entry with "-" until the deployment's alert is applied: the highest
// count one hub server reports for ENVOY_NOTIFICATIONS, above a line well below that cap, for 5
// minutes (infra/README.md, the generation grant), with the alert's read quoted in the change that
// lists the entry.
//
// Any other entry written with "-", Dispatch's or a listener's, is refused held_to_projects.
func scopeGrant(deps Deps, entry config.NATSService, grant natsgrant.Permissions, connection string) (natsgrant.Permissions, error) {
	switch {
	case entry.Kind == config.NATSEdgeListener:
		return natsgrant.Permissions{}, refuse(labelEdgeListener, "edge listener refused: no grant serves an edge listener: service "+entry.Name())
	case entry.AllProjects:
		return grant, nil
	case entry.Kind != config.NATSDaemon, deps.Exchange == nil, deps.Access == nil, deps.MemberKind == nil:
		return natsgrant.Permissions{}, refuse(labelHeldToProjects, "held to exchange projects, which this broker cannot read: service "+entry.Name())
	}
	person, projects, listed := deps.Exchange(entry.Account.Address)
	switch {
	case !listed:
		return natsgrant.Permissions{}, refuse(labelNoExchangeEntry, "account has no exchange entry: "+entry.Account.Address)
	case len(projects) == 0:
		return natsgrant.Permissions{}, refuse(labelNoProjects, "account's exchange entry names no project to hold it to: "+entry.Account.Address)
	case person == "":
		return natsgrant.Permissions{}, refuse(labelNoPerson, "account's exchange entry names no person whose access could hold it: "+entry.Account.Address)
	}
	if err := deps.held.refusal(entry, person, projects); err != nil {
		return natsgrant.Permissions{}, err
	}
	held, err := natsgrant.WithinProjects(grant, projects, entry.Account.Address, connection)
	if err != nil {
		return natsgrant.Permissions{}, refuse(labelGrantNotHoldable, "grant cannot be held to its projects: service "+entry.Name()+": "+err.Error())
	}
	return held, nil
}

// accessRefresh is how often the service reads Dispatch again, and accessFetchTimeout how long one
// question may take. accessRefresh is a var so a test can shorten it.
var accessRefresh = 20 * time.Second

const accessFetchTimeout = 10 * time.Second

// heldAccess is what the service holds of Dispatch for the daemon entries held to their exchange
// projects, so that no decision waits on Dispatch: the decision budget is 1.5 s (decideBudget), and
// a Dispatch call may take ten. A refresh asks, in parallel, Dispatch's answer about every project
// such an entry can name, for the person that entry's exchange entry acts for, and the member kind
// of every such person; run makes one at the start and one every accessRefresh after.
//
// Each answer is held on its own: an answer replaces the one held about its question, whatever the
// refresh's other questions did, and a question that fails (Dispatch unreachable, a timeout, an
// answer past its bound) keeps the answer held about it, logged at warn. Dispatch answering a
// member kind the broker does not know (projectaccess.ErrUnknownMemberKind) is an answer, held as
// such in place of the kind held before. Each answer is held with the moment it rests on, from
// which its age runs: the moment the Dispatch client gives with it, a project answer's
// projectaccess.Answer.AskedAt and a member kind's projectaccess.Client.MemberKindAsOf (when the
// client asked, or, for a full kind it answers from what it kept while Dispatch cannot be asked,
// the as_of of the kept answer), and else (a not-found, an answer from a source that keeps no
// clock) the moment its refresh began less projectaccess.CacheTTL, the oldest answer the Dispatch
// client may give from its cache, so an age is never less than it truly is. An answer
// projectaccess.KeptAnswerTTL old or more counts as no answer: past that bound the token exchange
// serves no answer the Dispatch client kept while Dispatch cannot be asked, so through an outage
// of Dispatch a held connection is refused no later than its account's token.
// A question no refresh has answered has no answer either, and a held connection that needs it is
// refused until a refresh answers it. If Dispatch refuses the broker's own account token on any
// question (401 or 403, dispatchread.ErrBrokerRefused), the service refuses every held connection
// that passes the exchange-entry checks, before it checks member kind. The token exchange also
// refuses every trade that asks Dispatch then. The service logs the refusal at error once per
// refresh. The refusal clears at the first later refresh that gets no refusal of the broker's token
// and holds a project's answer whose question was asked after the refusing refresh had all its
// answers (refusalSeen): Dispatch then answered with the token after it refused it. An answer the
// Dispatch client kept from before the refusal (projectaccess.CacheTTL; cmd/cipherd shares that
// client with the token exchange, so a person's trade can fill its cache) does not clear it, nor
// does a not-found or a member kind, which askedAfter does not read, nor a refresh that
// reached Dispatch for no question. An answer a person's trade left in that cache after the refusal
// does clear it. When Dispatch takes the token back inside the refusing refresh's own window, a
// trade's answer from that window, kept up to projectaccess.CacheTTL, does not count, so the clear
// can wait up to that long for an answer asked later. While Dispatch answers a question, the
// answer held about it is at most about a minute old by that reckoning, far inside the bound: the
// 30 s (projectaccess.CacheTTL) the Dispatch client may have kept it, the accessRefresh to the next
// refresh, and the accessFetchTimeout that refresh's question may take. Only a question Dispatch
// fails for most of an hour brings its answer to the bound.
type heldAccess struct {
	access     func(ctx context.Context, project, person string) (projectaccess.Answer, error)
	memberKind func(ctx context.Context, person string) (string, time.Time, error)
	asks       []heldKey
	persons    []string
	log        *slog.Logger
	// now is the clock a refresh and a decision read an answer's age on: time.Now, unless a test
	// of this package sets another before the service first reads it.
	now func() time.Time
	// read is closed once run's first refresh holds its answers (Service.HeldAnswersRead).
	read chan struct{}

	mu      sync.RWMutex
	answers map[heldKey]heldAnswer
	// kinds is each person's member kind as Dispatch last answered it.
	kinds map[string]heldKind
	// brokerRefused is whether Dispatch refused the broker's own account token in a refresh and
	// no later refresh has cleared it; refusalSeen is when the last refresh that got such a
	// refusal had all its answers, after which an answer's question must have been asked to clear
	// it.
	brokerRefused bool
	refusalSeen   time.Time
}

// heldKey is one question the service asks Dispatch about a project: whether person may see
// project.
type heldKey struct{ project, person string }

// heldAnswer is one project question's answer: that Dispatch holds no such project, or whether the
// person may see it; asOf is the moment it rests on, from which its age runs (heldAccess).
type heldAnswer struct {
	notFound, visible bool
	asOf              time.Time
}

// heldKind is one person's member kind as Dispatch answered it, "" for a kind the broker does not
// know; asOf is the moment it rests on, from which its age runs (heldAccess).
type heldKind struct {
	kind string
	asOf time.Time
}

// tooOld reports whether an answer resting on asOf counts as no answer at now: it is
// projectaccess.KeptAnswerTTL old or more, the bound past which the token exchange serves no answer
// kept while Dispatch cannot be asked (projectaccess.Client.Keep).
func tooOld(asOf, now time.Time) bool { return now.Sub(asOf) >= projectaccess.KeptAnswerTTL }

// newHeldAccess holds the answers about every project deps.Exchange gives a daemon entry of
// services written with "-", each asked for the person its exchange entry acts for, and the member
// kind of each such person; nil when the broker cannot read them (no exchange list, no Dispatch
// client) or no entry can name a project and a person. An entry whose exchange entry names no
// project or no person is refused before any answer is read (scopeGrant), so it asks nothing.
func newHeldAccess(deps Deps, services []config.NATSService) *heldAccess {
	if deps.Exchange == nil || deps.Access == nil || deps.MemberKind == nil {
		return nil
	}
	var asks []heldKey
	var persons []string
	for _, entry := range services {
		if entry.Kind != config.NATSDaemon || entry.AllProjects {
			continue
		}
		person, projects, _ := deps.Exchange(entry.Account.Address)
		if person == "" || len(projects) == 0 {
			continue
		}
		persons = append(persons, person)
		for _, project := range projects {
			asks = append(asks, heldKey{project: project, person: person})
		}
	}
	slices.SortFunc(asks, func(a, b heldKey) int {
		return cmp.Or(cmp.Compare(a.project, b.project), cmp.Compare(a.person, b.person))
	})
	asks = slices.Compact(asks)
	slices.Sort(persons)
	persons = slices.Compact(persons)
	if len(asks) == 0 {
		return nil
	}
	log := deps.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &heldAccess{
		access: deps.Access, memberKind: deps.MemberKind, asks: asks, persons: persons, log: log,
		now: deps.now, read: make(chan struct{}),
		answers: make(map[heldKey]heldAnswer, len(asks)), kinds: make(map[string]heldKind, len(persons)),
	}
}

// run makes a refresh now and every accessRefresh after, until ctx ends, one at a time: each
// refresh returns before the next begins, so no two overlap. It closes read once the first has
// held its answers. On a nil heldAccess (no entry held to projects) it returns at once.
func (h *heldAccess) run(ctx context.Context) {
	if h == nil {
		return
	}
	ticker := time.NewTicker(accessRefresh)
	defer ticker.Stop()
	h.refresh(ctx)
	close(h.read)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		h.refresh(ctx)
	}
}

// HeldAnswersRead returns once the service holds what its first read of Dispatch about the daemons
// held to their exchange projects answered (heldAccess: each project's answer and each person's
// member kind, or the failure that left one unanswered), at once when it holds no such daemon, or
// ctx's error when ctx ends first. A held daemon that connects before then is refused
// member_kind_unknown or project_access_unknown, and its client retries; a test whose client must
// be decided on Dispatch's answers waits for this after Ready.
func (s *Service) HeldAnswersRead(ctx context.Context) error {
	held := s.answer.deps.held
	if held == nil {
		return nil
	}
	select {
	case <-held.read:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// refresh asks Dispatch every held question, all at once, each bounded by accessFetchTimeout, and
// holds each answer it gets in place of the one held about its question, whatever its other
// questions did, a refusal of the broker's token among them, with the moment it rests on
// (heldAccess), or, for an answer that gives none, the start of the refresh less
// projectaccess.CacheTTL, read on h.now before any question is sent. A refusal of the
// broker's token sets brokerRefused and refusalSeen; a refresh with none clears brokerRefused when
// one of its project answers was asked after refusalSeen (askedAfter). It holds all of that before
// it writes any log line, since a write can block (report.go). It logs a refusal at error, naming
// the question Dispatch refused, since every held connection is then refused; else each failed
// question at warn, since the answer held about it is kept. refresh is not safe to run beside
// itself; run calls it one at a time.
func (h *heldAccess) refresh(ctx context.Context) {
	// earliest is the oldest moment an answer that gives no time of its own can rest on: the
	// Dispatch client may answer it from its cache, which keeps an answer for
	// projectaccess.CacheTTL after it was asked.
	earliest := h.now().Add(-projectaccess.CacheTTL)
	answers := make([]heldAnswer, len(h.asks))
	// errs is each project question's failure, nil for one answered; askedAt is when Dispatch was
	// asked the question an answer answers (projectaccess.Answer.AskedAt), zero for a not-found or a
	// source that keeps no clock. kinds and kindErrs are each person's member kind and failure.
	errs := make([]error, len(h.asks))
	askedAt := make([]time.Time, len(h.asks))
	kinds := make([]heldKind, len(h.persons))
	kindErrs := make([]error, len(h.persons))
	var wait sync.WaitGroup
	for i, ask := range h.asks {
		wait.Go(func() {
			fetch, cancel := context.WithTimeout(ctx, accessFetchTimeout)
			defer cancel()
			answer, err := h.access(fetch, ask.project, ask.person)
			switch {
			case errors.Is(err, projectaccess.ErrProjectNotFound):
				answers[i] = heldAnswer{notFound: true, asOf: earliest}
			case err != nil:
				errs[i] = err
			default:
				answers[i], askedAt[i] = heldAnswer{visible: answer.Visible, asOf: givenOr(answer.AskedAt, earliest)}, answer.AskedAt
			}
		})
	}
	for i, person := range h.persons {
		wait.Go(func() {
			fetch, cancel := context.WithTimeout(ctx, accessFetchTimeout)
			defer cancel()
			kind, asOf, err := h.memberKind(fetch, person)
			switch {
			case errors.Is(err, projectaccess.ErrUnknownMemberKind):
				kinds[i] = heldKind{asOf: earliest}
			case err != nil:
				kindErrs[i] = err
			default:
				kinds[i] = heldKind{kind: kind, asOf: givenOr(asOf, earliest)}
			}
		})
	}
	wait.Wait()
	answersIn := h.now()
	brokerRefused := func(err error) bool { return errors.Is(err, dispatchread.ErrBrokerRefused) }
	refused, kindRefused := slices.IndexFunc(errs, brokerRefused), slices.IndexFunc(kindErrs, brokerRefused)
	h.mu.Lock()
	for i, ask := range h.asks {
		if errs[i] == nil {
			h.answers[ask] = answers[i]
		}
	}
	for i, person := range h.persons {
		if kindErrs[i] == nil {
			h.kinds[person] = kinds[i]
		}
	}
	switch {
	case refused >= 0 || kindRefused >= 0:
		h.brokerRefused, h.refusalSeen = true, answersIn
	case h.brokerRefused && askedAfter(answers, errs, askedAt, h.refusalSeen):
		h.brokerRefused = false
	}
	h.mu.Unlock()
	if refused >= 0 || kindRefused >= 0 {
		var question string
		var err error
		if refused >= 0 {
			question, err = "project "+h.asks[refused].project, errs[refused]
		} else {
			question, err = "member kind of "+h.persons[kindRefused], kindErrs[kindRefused]
		}
		h.log.Error("natscallout: Dispatch refuses the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE), so every daemon held to its exchange projects is refused until Dispatch answers a question asked after this refresh with no such refusal", "question", question, "error", err.Error())
		return
	}
	if ctx.Err() != nil {
		return
	}
	for i, err := range errs {
		if err != nil {
			h.log.Warn("natscallout: Dispatch could not be asked about a project, so the answer held about it is kept", "question", "project "+h.asks[i].project, "error", err.Error())
		}
	}
	for i, err := range kindErrs {
		if err != nil {
			h.log.Warn("natscallout: Dispatch could not be asked a person's member kind, so the kind held for them is kept", "question", "member kind of "+h.persons[i], "error", err.Error())
		}
	}
}

// givenOr is the moment an answer gives, or earliest, the oldest moment it can rest on, where it
// gives none.
func givenOr(given, earliest time.Time) time.Time {
	if given.IsZero() {
		return earliest
	}
	return given
}

// refusal is entry's refusal by the answers held for person about projects, decided under one read
// lock, and nil when they admit it, in scopeGrant's order: a refusal of the broker's own account
// token no later refresh has cleared (brokerRefused), since every member kind and project answer is
// asked with that token; the person's member kind no refresh has answered, one whose answer is
// projectaccess.KeptAnswerTTL old or more (tooOld), which counts as none, or one answered as a kind
// the broker does not know; a limited member; then a project no refresh has answered yet, one whose
// answer is that old, one Dispatch does not hold, and one the person cannot see, each naming the
// first such project. projects is not empty. On a nil heldAccess nothing has an answer.
func (h *heldAccess) refusal(entry config.NATSService, person string, projects []string) error {
	if h == nil {
		return refuse(labelMemberKindUnknown, "member kind of the account's person not yet known: service "+entry.Name())
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.brokerRefused {
		// The token exchange refuses every trade that asks Dispatch while it refuses the broker's
		// token (oauth's refusedByDispatch), so every held connection is refused too, whichever
		// question of the refresh Dispatch refused; and since every member kind and project answer
		// is asked with that token, the refusal is the cause of any answer still missing.
		return refuse(labelAccessRefused, "Dispatch refuses the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE), so what the account's person may see is not known: service "+entry.Name())
	}
	now := h.now()
	member, answered := h.kinds[person]
	switch {
	case !answered:
		// No refresh has answered the person's member kind yet (the first is still running, or
		// Dispatch was down from the start); the client retries.
		return refuse(labelMemberKindUnknown, "member kind of the account's person not yet known: service "+entry.Name())
	case tooOld(member.asOf, now):
		// The kind held rests on an answer Dispatch gave at least the bound ago, past which the
		// token exchange serves no kind it kept, so it counts as none; the client retries.
		return refuse(labelMemberKindUnknown, "member kind of the account's person no longer known: the kind held for them is older than "+projectaccess.KeptAnswerTTL.String()+" and Dispatch has not answered since: service "+entry.Name())
	case member.kind == projectaccess.MemberRestricted:
		return refuse(labelLimitedMember, "account's person is a limited member, and a daemon's public consumers carry every public project's events: service "+entry.Name())
	case member.kind != projectaccess.MemberFull && member.kind != projectaccess.MemberNone:
		return refuse(labelMemberKindUnknown, "member kind of the account's person is one this broker does not know: service "+entry.Name())
	}
	var unknown, stale, missing, unseen string
	for _, project := range projects {
		held, known := h.answers[heldKey{project: project, person: person}]
		switch {
		case !known:
			unknown = cmp.Or(unknown, project)
		case tooOld(held.asOf, now):
			stale = cmp.Or(stale, project)
		case held.notFound:
			missing = cmp.Or(missing, project)
		case !held.visible:
			unseen = cmp.Or(unseen, project)
		}
	}
	switch {
	case unknown != "":
		// No refresh has answered about this project yet; the client retries.
		return refuse(labelProjectAccessUnknown, "project access not yet known: "+unknown)
	case stale != "":
		// The answer held about this project rests on one Dispatch gave at least the bound ago,
		// past which the token exchange serves no answer it kept, so it counts as none; the client
		// retries.
		return refuse(labelProjectAccessUnknown, "project access no longer known: the answer held about "+stale+" is older than "+projectaccess.KeptAnswerTTL.String()+" and Dispatch has not answered since")
	case missing != "":
		return refuse(labelProjectNotFound, "project not found: "+missing)
	case unseen != "":
		// The token exchange refuses this entry's token the same way (projectaccess.Visible): its
		// person cannot see the project, so neither may the connection.
		return refuse(labelProjectNotVisible, "project not visible to the account's person: "+unseen)
	}
	return nil
}

// askedAfter reports whether one of a refresh's project answers shows Dispatch answering the
// broker's token after seen: an answer (not a not-found, whose age the client does not report)
// whose question was asked after seen, or that comes from a source that keeps no clock (a zero
// AskedAt, which projectaccess.Visible also takes as fresh). An answer the Dispatch client kept
// from before seen is not one, since it says nothing about whether Dispatch refuses the broker's
// token now.
func askedAfter(answers []heldAnswer, errs []error, askedAt []time.Time, seen time.Time) bool {
	for i := range answers {
		if errs[i] == nil && !answers[i].notFound && (askedAt[i].IsZero() || askedAt[i].After(seen)) {
			return true
		}
	}
	return false
}
