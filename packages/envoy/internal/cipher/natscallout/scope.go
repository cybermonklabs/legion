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
// An edge listener's entry is refused: no grant serves an edge listener (dispatch://INFRA-6186).
// Its grant kept the listener's consumer calls, which take any filter, so no hold could narrow it.
//
// An entry written with "*" takes its grant whole: its kind's answer, held to no project.
//
// A daemon entry written with "-" is held to the projects the broker's own exchange list gives its
// account (Deps.Exchange), the one list that also decides the projects of a token minted for that
// account, and to what the token exchange holds that token to: the person its exchange entry acts
// for must see each project, as projectaccess.Visible requires before a mint. So a connection and
// that account's token cannot disagree. The grant is natsgrant.WithinProjects of the daemon's grant
// (natsgrant.Daemon) for those projects and the account: exactly the consumers of each project's
// table, the private form of each project and no other's, and the account's own reply prefix. It is
// refused, each cause under its own label and naming it, in this order: no Exchange, Access or
// MemberKind wired (held_to_projects); an account no exchange entry lists (no_exchange_entry); an
// entry that names no project (no_exchange_projects); an entry that names no person, a job
// account's (no_exchange_person); Dispatch refusing the broker's own account token, with which
// every member kind and project answer is asked, until Dispatch answers a question asked after the
// refusal was seen (project_access_refused); a person whose member kind no refresh has answered,
// or answered as a kind the broker does not know (member_kind_unknown); a limited member,
// projectaccess.MemberRestricted, since the table's public filters carry every public project's
// events (limited_member); a project no refresh has answered yet (project_access_unknown); one
// Dispatch does not hold (project_not_found); one the person cannot see (project_not_visible); and
// a grant WithinProjects cannot hold (grant_not_holdable). Each answer is the one Dispatch last
// gave (heldAccess): Dispatch is never asked inside a decision, which reads only the answers the
// service holds.
//
// Any other entry written with "-", Dispatch's or a listener's, is refused held_to_projects, as
// every such entry was before a daemon could be held.
func scopeGrant(deps Deps, entry config.NATSService, grant natsgrant.Permissions) (natsgrant.Permissions, error) {
	switch {
	case entry.Kind == config.NATSEdgeListener:
		return natsgrant.Permissions{}, refuse(labelEdgeListener, "edge listener refused: no grant serves an edge listener: service "+entry.Name())
	case entry.AllProjects:
		return grant, nil
	case entry.Kind != config.NATSDaemon, deps.Exchange == nil, deps.Access == nil, deps.MemberKind == nil:
		return natsgrant.Permissions{}, refuse(labelHeldToProjects, "held to exchange projects, which this broker cannot read: service "+entry.Name())
	}
	person, projects, listed := deps.Exchange(entry.Account)
	switch {
	case !listed:
		return natsgrant.Permissions{}, refuse(labelNoExchangeEntry, "account has no exchange entry: "+entry.Account)
	case len(projects) == 0:
		return natsgrant.Permissions{}, refuse(labelNoProjects, "account's exchange entry names no project to hold it to: "+entry.Account)
	case person == "":
		return natsgrant.Permissions{}, refuse(labelNoPerson, "account's exchange entry names no person whose access could hold it: "+entry.Account)
	}
	if err := deps.held.refusal(entry, person, projects); err != nil {
		return natsgrant.Permissions{}, err
	}
	held, err := natsgrant.WithinProjects(grant, projects, entry.Account)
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
// such in place of the kind held before. A held answer is used however old it is. A question no
// refresh has answered yet has no answer, and a held connection that needs it is refused until one
// does. The one exception joins a whole refresh: Dispatch refusing the broker's own account token
// (a 401 or 403, dispatchread.ErrBrokerRefused) on any question of a refresh, a project's or a
// member kind's, refuses every held connection whose person's member kind admits it, since the
// token exchange refuses every trade that asks Dispatch then; it is logged at error once a
// refresh. The refusal clears at the first later refresh that gets no refusal of the broker's token
// and holds a project's answer whose question was asked after the refusing refresh had all its
// answers (refusalSeen): Dispatch then answered with the token after it refused it. An answer the
// Dispatch client kept from before the refusal (projectaccess.CacheTTL; cmd/cipherd shares that
// client with the token exchange, so a person's trade can fill its cache) does not clear it, nor
// does a not-found or a member kind, whose age the client does not report, nor a refresh that
// reached Dispatch for no question. An answer a person's trade left in that cache after the refusal
// does clear it. When Dispatch takes the token back inside the refusing refresh's own window, a
// trade's answer from that window, kept up to projectaccess.CacheTTL, does not count, so the clear
// can wait up to that long for an answer asked later. While Dispatch answers, an answer held is at
// most about a minute old: the 30 s (projectaccess.CacheTTL) the Dispatch client may have kept it,
// the accessRefresh to the next refresh, and the accessFetchTimeout its question may take.
type heldAccess struct {
	access     func(ctx context.Context, project, person string) (projectaccess.Answer, error)
	memberKind func(ctx context.Context, person string) (string, error)
	asks       []heldKey
	persons    []string
	log        *slog.Logger
	// read is closed once run's first refresh holds its answers (Service.HeldAnswersRead).
	read chan struct{}

	mu      sync.RWMutex
	answers map[heldKey]heldAnswer
	// kinds is each person's member kind as Dispatch last answered it, "" for a kind the broker
	// does not know.
	kinds map[string]string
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
// person may see it.
type heldAnswer struct{ notFound, visible bool }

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
		person, projects, _ := deps.Exchange(entry.Account)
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
		read:    make(chan struct{}),
		answers: make(map[heldKey]heldAnswer, len(asks)), kinds: make(map[string]string, len(persons)),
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
// questions did, a refusal of the broker's token among them. A refusal of the broker's token sets
// brokerRefused and refusalSeen; a refresh with none clears brokerRefused when one of its project
// answers was asked after refusalSeen (askedAfter). It holds all of that before it writes any log
// line, since a write can block (report.go). It logs a refusal at error, naming the question
// Dispatch refused, since every held connection is then refused; else each failed question at
// warn, since the answer held about it is kept. refresh is not safe to run beside itself; run calls
// it one at a time.
func (h *heldAccess) refresh(ctx context.Context) {
	answers := make([]heldAnswer, len(h.asks))
	// errs is each project question's failure, nil for one answered; askedAt is when Dispatch was
	// asked the question an answer answers (projectaccess.Answer.AskedAt), zero for a not-found or a
	// source that keeps no clock. kinds and kindErrs are each person's member kind and failure.
	errs := make([]error, len(h.asks))
	askedAt := make([]time.Time, len(h.asks))
	kinds := make([]string, len(h.persons))
	kindErrs := make([]error, len(h.persons))
	var wait sync.WaitGroup
	for i, ask := range h.asks {
		wait.Go(func() {
			fetch, cancel := context.WithTimeout(ctx, accessFetchTimeout)
			defer cancel()
			answer, err := h.access(fetch, ask.project, ask.person)
			switch {
			case errors.Is(err, projectaccess.ErrProjectNotFound):
				answers[i] = heldAnswer{notFound: true}
			case err != nil:
				errs[i] = err
			default:
				answers[i], askedAt[i] = heldAnswer{visible: answer.Visible}, answer.AskedAt
			}
		})
	}
	for i, person := range h.persons {
		wait.Go(func() {
			fetch, cancel := context.WithTimeout(ctx, accessFetchTimeout)
			defer cancel()
			kind, err := h.memberKind(fetch, person)
			switch {
			case errors.Is(err, projectaccess.ErrUnknownMemberKind):
				kinds[i] = ""
			case err != nil:
				kindErrs[i] = err
			default:
				kinds[i] = kind
			}
		})
	}
	wait.Wait()
	answersIn := time.Now()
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

// refusal is entry's refusal by the answers held for person about projects, decided under one read
// lock, and nil when they admit it, in scopeGrant's order: a refusal of the broker's own account
// token no later refresh has cleared (brokerRefused), since every member kind and project answer is
// asked with that token; the person's member kind no refresh has answered, or answered as a kind the
// broker does not know; a limited member; then a project no refresh has answered yet, one Dispatch
// does not hold, and one the person cannot see, each naming the first such project. projects is not
// empty. On a nil heldAccess nothing has an answer.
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
	kind, answered := h.kinds[person]
	switch {
	case !answered:
		// No refresh has answered the person's member kind yet (the first is still running, or
		// Dispatch was down from the start); the client retries.
		return refuse(labelMemberKindUnknown, "member kind of the account's person not yet known: service "+entry.Name())
	case kind == projectaccess.MemberRestricted:
		return refuse(labelLimitedMember, "account's person is a limited member, and a daemon's public consumers carry every public project's events: service "+entry.Name())
	case kind != projectaccess.MemberFull && kind != projectaccess.MemberNone:
		return refuse(labelMemberKindUnknown, "member kind of the account's person is one this broker does not know: service "+entry.Name())
	}
	var unknown, missing, unseen string
	for _, project := range projects {
		held, known := h.answers[heldKey{project: project, person: person}]
		switch {
		case !known:
			unknown = cmp.Or(unknown, project)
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
