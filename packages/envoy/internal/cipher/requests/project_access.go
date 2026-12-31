package requests

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
)

// ErrProjectAccessUnavailable is a request, release, decision or airlock connection that holds a
// secret tagged with a project the broker could not ask Dispatch about: its project-access client
// failed, or the broker holds none. Nothing is released; the session asks again once Dispatch
// answers. A request or release of a secret with no tag never meets it. A person's decision, and a
// route that names a record or grant for a person, meet it too when Dispatch cannot say whether
// that person may see the row (maySeeRecord, which reads the projects its reason's issue keys
// name): nothing is decided or written and the request stays pending. An approver's list never
// fails with it; it leaves that one row out (logRowUnanswered).
var ErrProjectAccessUnavailable = errors.New("the broker could not ask Dispatch about the project of a requested secret")

// errProjectNotNamed is stillAllowed's refusal of a granted name whose private project the
// session does not name or its login does not open, or whose project Dispatch no longer holds: the
// project turned private, its person left the project's access list, or the tag now names another
// project. Values, the airlock and reuseLiveGrant end such a grant for good (endGrant), so making
// the project public again, or putting the person back, never revives it; the session asks again.
var errProjectNotNamed = errors.New("project not named")

// airlockProjectRecheck bounds how long the airlock proxy may hold the values of a grant that
// holds a project-tagged name, and a project-channels value released to a credential that names
// any project: every such AirlockSecret expires no later than the read time plus this, and the
// proxy drops a value within its own mintAgainBefore of that expiry, so a pod holding values
// re-runs the release checks (AirlockValues, checkRelease) within this bound of the read. Whether
// a project is private, and which channels its owner allows, are Dispatch's, not the policy
// version's, so nothing else would make the proxy read a held value again when access is lost or
// a named project turns private.
const airlockProjectRecheck = 10 * time.Minute

// projectFacts is what a release's policy check reads of Dispatch for one credential and one set
// of names: the projects the credential names that its person may see, those of them its login
// opens, and the state of each project a tagged name among them carries. It is plain data, resolved
// before any transaction.
type projectFacts struct {
	// projects keeps the projects whose secrets the login does not open: channelsOf reads a private
	// project that is not here as one its person lost, and limits the credential to no channel.
	projects []string
	// opens are the tagged projects among projects whose secrets the login gets (loginOpens).
	opens  []string
	states map[string]policy.ProjectState
	// named are the projects the credential names, before the visibility filter projects is the
	// result of, resolved only when a requested name carries a project-channels tag, which is the
	// one rule that reads them (policy.Requester.ListsPrivate).
	named []string
	// person is who the credential acts for, for the channel limit's own reads. It is empty for a
	// credential that acts for no person, a job entry's pod or machine among them, whose list is
	// its entry's (credentialProjects): such a credential sees no private project, so projects
	// holds none of its list and the channel limit asks Dispatch nothing about it.
	person string
	// asked is when the oldest answer of Dispatch's these facts rest on was asked, and zero for
	// facts that asked Dispatch nothing: the age a decision made on them is checked by
	// (atDecision).
	asked time.Time
}

// requester is r with these facts, the form policy.Set.Evaluate reads them in.
func (f projectFacts) requester(r policy.Requester) policy.Requester {
	r.Projects, r.ProjectStates, r.Named = f.opens, f.states, f.named
	return r
}

// atDecision is the one rule for how old a project fact a decision rests on may be: younger than
// projectaccess.CacheTTL when the decision is made, the bound on how long a project turned private,
// or a person taken off its list, goes on passing a check here. collect reads Dispatch and answers
// what the decision rests on, the decision itself included, and when the oldest answer under it
// was asked; collect returning is the moment of the decision, so the age is measured then and
// never at a read's start. Each answer is young when it is read, from the cache or from Dispatch,
// but the reads are one at a time and each may take up to 10 s, so an early answer can age past
// the bound while the later ones are read. Such a decision is collected once more under
// projectaccess.Fresh, which asks Dispatch every question again, with again set, so a collect that
// decides on facts its caller read before it reads those again too; one whose answers aged past
// the bound a second time is ErrProjectAccessUnavailable: it fails closed, and nothing is decided
// on an aged fact. An error collect answers is answered as it is.
func atDecision[T any](ctx context.Context, a projectaccess.Access, collect func(ctx context.Context, again bool) (T, time.Time, error)) (T, error) {
	got, asked, err := collect(ctx, false)
	if err != nil || !projectaccess.Stale(a, asked) {
		return got, err
	}
	got, asked, err = collect(projectaccess.Fresh(ctx), true)
	if err != nil || !projectaccess.Stale(a, asked) {
		return got, err
	}
	var none T
	return none, fmt.Errorf("%w: the answers a decision rests on aged past %s before it was made, and again when asked afresh", ErrProjectAccessUnavailable, projectaccess.CacheTTL)
}

// anyChannelLimited reports whether any of names carries a project-channels tag, the one tag
// whose rule reads the credential's own projects rather than the secret's.
func anyChannelLimited(set *policy.Set, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return set.Secrets[name].ProjectChannels != "" })
}

// taggedProjects is each distinct project a name of names is tagged with in set, sorted, and nil
// when none is.
func taggedProjects(set *policy.Set, names []string) []string {
	var tagged []string
	for _, name := range names {
		if project := set.Secrets[name].Project; project != "" && !slices.Contains(tagged, project) {
			tagged = append(tagged, project)
		}
	}
	slices.Sort(tagged)
	return tagged
}

// anyProjectTagged reports whether set tags any of granted with a project: a grant of such a name
// is checked again on every release, since whether its project is private is Dispatch's state and
// not in the policy version.
func anyProjectTagged(set *policy.Set, granted []requestedSecret) bool {
	return slices.ContainsFunc(granted, func(g requestedSecret) bool { return set.Secrets[g.name].Project != "" })
}

// credentialProjects is the person a credential acts for and the projects it names. principal is
// enrollment e as the policy reads it (principalOf, or the principal Create was handed), and its
// person decides, as it decides requester's: a session that acts for a person names the projects
// its enrollment recorded, and so does a person's pod while it acts for its person (operatorOf:
// BROKER_POD_OPERATORS still maps its account to them, or its role namespace's roster group still
// admits them), since it named them when it enrolled as that session does and was checked against
// that person (enroll.Service.Create). A credential that acts for no person names what e's account
// maps to: a pod of no person the one project its operator's entry maps its service account to
// (exchange.Set.MappedProjects), checked against that entry's person, and so does a person's pod
// that acts for no person now — but only while that entry names the issuer whose token enrolled
// the pod (exchange.Set.MappedProjectsFrom), and the exchange refuses another issuer's token too.
// The enrollment records that issuer's URL, read as its name in BROKER_K8S_OIDC_ISSUER (Issuers,
// oidc.IssuerName): one recording none was enrolled before enrollments recorded one, under the
// first issuer, and a URL the setting no longer holds is no issuer's, so such a pod names no
// project. A machine's own session names the one its fleet's Google account maps to; anything else
// names none. A job entry
// (BROKER_EXCHANGE_JOB_ACCOUNTS for a pod, BROKER_VM_EXCHANGE_JOB_ACCOUNTS for a machine) maps its
// identity to its whole list and no person: a named list's one project, or a public list's private
// projects, the list its token carries. A pod's job entry gives that list only while it names the
// issuer whose token enrolled the pod, as every pod's entry does. Such a credential acts for no
// person, so it sees no private project of its list (collectProjectFacts).
func (m *Machine) credentialProjects(principal SessionPrincipal, e enrollmentRow) (person string, projects []string) {
	if principal.Person != "" {
		return principal.Person, principal.Projects
	}
	return m.accountProjects(e)
}

// accountProjects is the person and the projects that an operator's entry gives the account that
// e's own token proved, under credentialProjects' rules for an entry. A session that enrolled with
// no token of its own has none.
func (m *Machine) accountProjects(e enrollmentRow) (person string, projects []string) {
	switch {
	case m.Exchange == nil || m.Subjects == nil || e.Subject == nil:
		return "", nil
	case e.Kind == "pod":
		issuer, known := oidc.IssuerName(m.Issuers, e.Issuer)
		if !known {
			return "", nil
		}
		person, projects, _ := m.Exchange.MappedProjectsFrom(m.Subjects.PodPrincipal(*e.Subject), issuer)
		return person, projects
	case e.Kind == "session":
		if read := m.Subjects.ReadSubject(*e.Subject); read.Kind == identity.SubjectMachine {
			person, projects, _ := m.Exchange.MappedProjects(read.Principal)
			return person, projects
		}
	}
	return "", nil
}

// projectFacts resolves, on the pool and before any transaction, what Evaluate needs of Dispatch
// for e asking for names under set, e read as the policy reads it (principalOf): projectFactsFor.
func (m *Machine) projectFacts(ctx context.Context, e enrollmentRow, names []string, set *policy.Set) (projectFacts, error) {
	return m.projectFactsFor(ctx, m.principalOf(e), e, names, set)
}

// projectFactsFor resolves, on the pool and before any transaction, what Evaluate needs of
// Dispatch for principal, enrollment e as the policy reads it, asking for names under set: one
// state per distinct project tag among names (projectaccess.Access.States: present, private or
// public; Missing, missing), and the projects the credential names (credentialProjects) that its
// person may still see and its login opens (loginOpens), of those tags alone, since Evaluate
// reads that list for a tagged private secret and for nothing else. Where a requested name carries a
// project-channels tag, the states of the credential's own named projects are resolved too, because
// that rule reads them whatever project the secret belongs to (policy.Requester.ListsPrivate). A
// request holding neither tag asks Dispatch nothing at all. The states, and whether the person may
// see each private project named, are asked afresh where the login does not open one of the projects.
// Under a login that opens them all, only the state of a tagged project that the session does not name
// is asked afresh.
// A failure to ask is ErrProjectAccessUnavailable: the secret is withheld, and a grant of it stays
// live for a later check.
// Create reads it for the principal the authentication adapter proved, and every other caller
// through projectFacts.
//
// Every answer the facts rest on is younger than projectaccess.CacheTTL when projectFactsFor
// returns (atDecision), and the caller decides on them then: a release (checkRelease) reads the
// requester's own rows first and evaluates the names with nothing between, as JudgePolicy and the
// airlock's connection check (airlockProjectRule) do. A request (Create) and a decision
// (applyDecisionAttempt) evaluate the names again inside their transaction, where Dispatch is
// never asked; they release no value, and every grant of a name these facts are read for is
// checked again on facts of its own at each release (checkRelease's anyProjectTagged and
// anyChannelLimited).
func (m *Machine) projectFactsFor(ctx context.Context, principal SessionPrincipal, e enrollmentRow, names []string, set *policy.Set) (projectFacts, error) {
	return atDecision(ctx, m.Projects, func(ctx context.Context, _ bool) (projectFacts, time.Time, error) {
		facts, err := m.collectProjectFactsFor(ctx, principal, e, names, set)
		return facts, facts.asked, err
	})
}

// collectProjectFacts is projectFacts without the bound on its answers' age, for a caller that
// reads Dispatch further before it decides and so checks the age of everything it read at once
// (atDecision): the approval's decision, the judge's project check and the listings.
func (m *Machine) collectProjectFacts(ctx context.Context, e enrollmentRow, names []string, set *policy.Set) (projectFacts, error) {
	return m.collectProjectFactsFor(ctx, m.principalOf(e), e, names, set)
}

// collectProjectFactsFor is projectFactsFor without the bound on its answers' age.
func (m *Machine) collectProjectFactsFor(ctx context.Context, principal SessionPrincipal, e enrollmentRow, names []string, set *policy.Set) (projectFacts, error) {
	person, named := m.credentialProjects(principal, e)
	tagged := taggedProjects(set, names)
	limited := anyChannelLimited(set, names)
	if len(tagged) == 0 && (!limited || len(named) == 0) {
		return projectFacts{}, nil
	}
	if m.Projects == nil {
		if len(tagged) == 0 {
			return projectFacts{}, nil
		}
		return projectFacts{}, fmt.Errorf("%w: this broker holds no client of Dispatch's project access", ErrProjectAccessUnavailable)
	}
	asking := tagged
	if limited {
		asking = slices.Concat(tagged, named)
		slices.Sort(asking)
		asking = slices.Compact(asking)
	}
	opens, err := m.loginOpens(ctx, e, person)
	if err != nil {
		return projectFacts{}, err
	}
	// The client may answer from what it kept for projectaccess.CacheTTL. A login that does not open a
	// project would go on getting that project's secrets for as long after the project turned private,
	// and a Slack token under an old channel limit or none. channelsOf reads the person's answer again
	// from the client, which by then keeps the one asked for here.
	reads := ctx
	var unnamed []string
	if slices.ContainsFunc(asking, func(project string) bool { return !opens(project) }) {
		reads = projectaccess.Fresh(ctx)
	} else if e.ID != "" {
		// A session gets the secrets of a project that it does not name only while the project is public,
		// whatever its login opens.
		unnamed = slices.DeleteFunc(slices.Clone(tagged), func(project string) bool { return slices.Contains(named, project) })
	}
	answers := make(map[string]projectaccess.Answer, len(asking))
	ask := func(ctx context.Context, projects []string) error {
		if len(projects) == 0 {
			return nil
		}
		states, err := m.states(ctx, projects)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrProjectAccessUnavailable, err)
		}
		maps.Copy(answers, states)
		return nil
	}
	if err := ask(projectaccess.Fresh(ctx), unnamed); err != nil {
		return projectFacts{}, err
	}
	if err := ask(reads, slices.DeleteFunc(slices.Clone(asking), func(project string) bool { return slices.Contains(unnamed, project) })); err != nil {
		return projectFacts{}, err
	}
	facts := projectFacts{states: make(map[string]policy.ProjectState, len(asking)), person: person}
	if limited {
		facts.named = named
	}
	for _, project := range asking {
		answer, held := answers[project]
		facts.asked = projectaccess.Oldest(facts.asked, answer.AskedAt)
		switch {
		case !held || answer.Missing:
			facts.states[project] = policy.ProjectMissing
		case answer.Private():
			facts.states[project] = policy.ProjectPrivate
		case answer.Public():
			facts.states[project] = policy.ProjectPublic
		default:
			return projectFacts{}, fmt.Errorf("%w: %w: %q for %s", ErrProjectAccessUnavailable, projectaccess.ErrUnknownVisibility, answer.Visibility, project)
		}
	}
	if person == "" {
		return facts, nil
	}
	for _, project := range named {
		if facts.states[project] != policy.ProjectPrivate {
			continue
		}
		asked, err := projectaccess.VisibleAsOf(reads, m.Projects, person, []string{project})
		switch {
		case err == nil:
			facts.projects = append(facts.projects, project)
			facts.asked = projectaccess.Oldest(facts.asked, asked)
		case !errors.Is(err, projectaccess.ErrNotVisible):
			return projectFacts{}, fmt.Errorf("%w: %v", ErrProjectAccessUnavailable, err)
		}
	}
	facts.opens = slices.DeleteFunc(slices.Clone(facts.projects), func(project string) bool {
		return !slices.Contains(tagged, project) || !opens(project)
	})
	return facts, nil
}

// loginOpens answers which private projects e's login opens, of those that e names and that person,
// whom e acts for, may see. A sign-in that the person confirmed by hand on the machine opens them
// all. Any other login is one that a shared machine or pod can hold: it shows whom the session acts
// for and not whose project runs there, so it opens only the project that an operator's entry gives
// e's own account for that same person. The login is read each time from the row e enrolled under,
// and one that the broker cannot read as a sign-in is held to that second rule.
func (m *Machine) loginOpens(ctx context.Context, e enrollmentRow, person string) (func(project string) bool, error) {
	all := func(string) bool { return true }
	if e.ID == "" && person == "" {
		// secretProjects and JudgeProject read a secret's project for no session: there is no login to
		// read, and no value is released on their answer.
		return all, nil
	}
	// e.Subject is an account's and is nil under a sign-in, so it cannot tell a sign-in from a login
	// that a shared machine holds.
	var login string
	if err := m.Store.Pool.QueryRow(ctx, `select coalesce((select c.subject from enrollments e
		join launcher_credentials c on c.id = e.launcher_credential_id where e.id=$1), '')`, e.ID).Scan(&login); err != nil {
		return nil, fmt.Errorf("read the login the session enrolled under: %w", err)
	}
	if m.Subjects != nil && m.Subjects.ReadSubject(login).Kind == identity.SubjectSignIn {
		return all, nil
	}
	mappedFor, mapped := m.accountProjects(e)
	if mappedFor == "" || record.CanonicalLogin(mappedFor) != record.CanonicalLogin(person) {
		// A job's entry names no person, so its list opens no private project.
		return func(string) bool { return false }, nil
	}
	return func(project string) bool { return slices.Contains(mapped, project) }, nil
}

// ChannelsMissingMessage is the log line for a private project whose Dispatch answered no
// slack_channels key at all, a Dispatch that does not send the key: the broker limits that
// project's credentials to no channel rather than read the missing key as no limit, so Dispatch
// and the broker deploy in either order safely.
const ChannelsMissingMessage = "a private project's access answer carries no slack_channels; its credentials post to no channel until Dispatch has dispatch://INFRA-3862's #t-a-31"

// logThrottle is when each key's log line was last written, so a line a release or a listing
// would repeat on every call is written once per key per projectaccess.CacheTTL, the age after
// which the broker asks Dispatch again anyway. A Machine holds one per line it throttles.
type logThrottle struct {
	mu sync.Mutex
	at map[string]time.Time
}

// due reports whether key's line may be written now, and if so counts it written. Keys last
// written longer than projectaccess.CacheTTL ago are dropped as it goes, so the map holds only
// the keys of the last CacheTTL.
func (l *logThrottle) due(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if at, ok := l.at[key]; ok && now.Sub(at) < projectaccess.CacheTTL {
		return false
	}
	if l.at == nil {
		l.at = map[string]time.Time{}
	}
	for held, at := range l.at {
		if now.Sub(at) >= projectaccess.CacheTTL {
			delete(l.at, held)
		}
	}
	l.at[key] = now
	return true
}

// channelReadReserve is what the airlock's release (AirlockValues) keeps of its grant read's bound,
// wire.ReleaseDeadline (25 seconds, the proxy's grantReads), after channelLimit's reads of
// Dispatch: the project facts it reads again afresh (collectProjectFacts) and each private
// project's channels (channelsOf). They come after the release's checks, its store reads and its
// mints, and end that long before the read's deadline (projectaccess.ReadContext), with no limit of
// their own, since nothing reads Dispatch after them; a context with no deadline gets no limit
// here, only the client's own. A read it ends is one Dispatch did not answer, which limits the
// token to no channel, as during an outage, and what is left is the one transaction that records
// the release (auditGrantUsed): it takes the grant's row for share, which can wait on a revoke or
// an adoption committing, reads that the grant and its enrollment are still live, and writes the
// grant.used row, without which no value leaves the broker. It takes milliseconds on a database
// that answers, and the reserve holds it on one that is slow.
const channelReadReserve = 2 * time.Second

// channelLimit is the channels a grant's credential may post to, and whether it is limited at
// all. It is limited when the grant holds a project-channels name and one of the projects its
// credential names is private (policy.Requester.ListsPrivate, read from the unfiltered list). The
// channels are then those every such project's owner allowed: the intersection, sorted, never
// nil, so content of any named project lands only where all of their owners allow. They are empty
// when the person can no longer see one of those projects, when a project's answer carries no
// slack_channels key, when Dispatch did not answer, and when the lists share no channel; they
// are never unlimited. A grant holding no project-channels name, or a credential naming no
// private project, is unlimited and asks Dispatch nothing here; the answers it reads otherwise
// are the ones projectFacts already put in the client's cache.
//
// It decides on the release's own facts, which the values' reads since checkRelease have aged,
// and on its own reads of the channels, so the decision is held to atDecision's bound like any
// other: facts that aged past it are read again, afresh, and decided on as read, and a limit whose
// answers aged past it again is the limit to no channel. Its reads of Dispatch end
// channelReadReserve before ctx's deadline (projectaccess.ReadContext), and one they cut short is
// one Dispatch did not answer, the limit to no channel, so the release has its time to record its
// use.
func (m *Machine) channelLimit(ctx context.Context, checked grantRelease) ([]string, bool) {
	names := make([]string, len(checked.granted))
	for i, g := range checked.granted {
		names[i] = g.name
	}
	if !anyChannelLimited(checked.set, names) {
		return nil, false
	}
	read, cancel := projectaccess.ReadContext(ctx, 0, channelReadReserve)
	defer cancel()
	limit, err := m.limitOn(read, checked.facts, func(ctx context.Context) (projectFacts, error) {
		return m.collectProjectFacts(ctx, checked.enr, names, checked.set)
	})
	if err != nil {
		return []string{}, true
	}
	return limit.channels, limit.limited
}

// limitOn is the channel limit that facts put on a credential, held to atDecision's bound: collect
// reads the facts again where they aged past it.
func (m *Machine) limitOn(ctx context.Context, facts projectFacts, collect func(ctx context.Context) (projectFacts, error)) (channelGrant, error) {
	return atDecision(ctx, m.Projects, func(ctx context.Context, again bool) (channelGrant, time.Time, error) {
		if again {
			var err error
			if facts, err = collect(ctx); err != nil {
				return channelGrant{}, time.Time{}, err
			}
		}
		limit, asked := m.channelsOf(ctx, facts)
		return limit, projectaccess.Oldest(facts.asked, asked), nil
	})
}

// channelGrant is what limitOn answers: the channels, and whether they limit at all.
type channelGrant struct {
	channels []string
	limited  bool
}

// channelsOf is limitOn's decision on facts, and when the oldest answer it read itself was
// asked: zero when it read none.
func (m *Machine) channelsOf(ctx context.Context, facts projectFacts) (channelGrant, time.Time) {
	none := channelGrant{channels: []string{}, limited: true}
	if !facts.requester(policy.Requester{}).ListsPrivate() {
		return channelGrant{}, time.Time{}
	}
	var allowed []string
	var asked time.Time
	first := true
	for _, project := range facts.named {
		if facts.states[project] != policy.ProjectPrivate {
			continue
		}
		if !slices.Contains(facts.projects, project) {
			return none, asked
		}
		answer, err := m.Projects.Access(ctx, project, facts.person)
		if err != nil {
			return none, asked
		}
		asked = projectaccess.Oldest(asked, answer.AskedAt)
		if !answer.SlackChannelsPresent {
			m.logChannelsMissing(project)
			return none, asked
		}
		listed := slices.Compact(slices.Sorted(slices.Values(answer.SlackChannels)))
		if first {
			allowed, first = listed, false
			continue
		}
		allowed = slices.DeleteFunc(allowed, func(channel string) bool { return !slices.Contains(listed, channel) })
	}
	if allowed == nil {
		return none, asked
	}
	return channelGrant{channels: allowed, limited: true}, asked
}

// logChannelsMissing writes ChannelsMissingMessage for project once per projectaccess.CacheTTL.
func (m *Machine) logChannelsMissing(project string) {
	if m.channelsMissingLogged.due(project) {
		m.logger().Warn(ChannelsMissingMessage, "project", project)
	}
}

// rowUnansweredMessage is the log line for a row an approver's list leaves out because the
// broker could not ask Dispatch whether the reader may see it (ErrProjectAccessUnavailable): the
// row is hidden from that list alone, failing closed, and the rest of the list is answered. A
// row whose responsible person is someone else has lines of its own (fallbackUnreadMessage,
// fallbackCutMessage), since such a row belongs on the list only where that person may not see it.
const rowUnansweredMessage = "an approver's list leaves out a row whose project Dispatch could not be asked about; it is listed again once Dispatch answers"

// logRowUnanswered writes rowUnansweredMessage for the one row key names, with attrs and err,
// once per projectaccess.CacheTTL however often its list is read: a list is read on every 15 s
// poll of every open Inbox tab, and one line per row says all an operator needs.
func (m *Machine) logRowUnanswered(key string, err error, attrs ...any) {
	if m.rowsUnansweredLogged.due(key) {
		m.logger().Warn(rowUnansweredMessage, append(attrs, "error", err)...)
	}
}

// fallbackUnreadMessage is the log line for a row whose responsible person is someone else
// (listedInStead) that an approver's list leaves out because a read of Dispatch failed, the
// reader's or that person's. All the broker knows is that it could not tell whether the row
// belongs on the list, which it does only where that person may not see it; so the line names
// the person, and an operator who finds that person off the row's project has found a request
// waiting on nobody's list.
const fallbackUnreadMessage = "an approver's list leaves out a row whose responsible person is someone else, since Dispatch could not be asked whether the row belongs there too; it belongs there only where that person may not see it"

// logFallbackUnread writes fallbackUnreadMessage for the record recordID, naming responsible, the
// person its record names, and err, the read's error, once per projectaccess.CacheTTL however
// often its list is read, as logRowUnanswered does.
func (m *Machine) logFallbackUnread(recordID, responsible string, err error) {
	if m.rowsUnansweredLogged.due("fallback " + recordID) {
		m.logger().Warn(fallbackUnreadMessage, "list", "pending", "record", recordID, "responsible", responsible, "error", err)
	}
}

// fallbackCutMessage is the log line for the rows whose responsible person is someone else
// (listedInStead) that an approver's list leaves out unread because its time for them ran out
// (listFallbackBound). Each such row is listed for its responsible person wherever that person may
// see it, and the broker read nothing that says which rows are not; so the line counts them, one
// line for the list, rather than name every row as a request that may wait on nobody's list.
const fallbackCutMessage = "an approver's list leaves out, unread, rows whose responsible person is someone else, since its time for reading them ran out; each belongs there only where that person may not see it"

// logFallbackCut writes fallbackCutMessage for reader's list, counting rows and naming err, the
// fallback rows' clock's error, once per reader per projectaccess.CacheTTL however often that
// list is read: a list is read on every 15 s poll of every open Inbox tab, and while Dispatch is
// slow every one of them runs out of the clock.
func (m *Machine) logFallbackCut(reader string, rows int, err error) {
	if m.rowsUnansweredLogged.due("cut " + reader) {
		m.logger().Warn(fallbackCutMessage, "list", "pending", "reader", reader, "rows", rows, "bound", listFallbackBound, "error", err)
	}
}

// projectNotNamed is the refusal of a granted name the session may no longer have for its
// project's sake, which ends the grant for good (errProjectNotNamed).
func projectNotNamed(name string) error {
	return fmt.Errorf("%w: %w: %s belongs to a private project that this session does not name or its login does not open", ErrGrantNotLive, errProjectNotNamed, name)
}

// projectDeny reports whether d is a Deny the project tag decided.
func projectDeny(d policy.Decision) bool {
	return d.Outcome == policy.Deny && (d.Reason == policy.ReasonProjectNotNamed || d.Reason == policy.ReasonProjectMissing)
}

// SecretProject is one requested secret's project, for the approval page: the secret, the key its
// dispatch-project tag names, and whether that project is private (or one Dispatch does not hold,
// which the page shows the same way).
type SecretProject struct {
	Name, Project string
	Private       bool
}

// secretProjects answers the project of each of names the live policy tags with one, in names'
// order, and when the oldest answer of Dispatch's the list rests on was asked; a name of no
// project is left out, and a set of names none of which is tagged asks Dispatch nothing. It
// decides nothing itself: a reader that decides on the list (maySeeRecord, hideFromSession) holds
// the list's age and its own reads' to atDecision's bound together.
func (m *Machine) secretProjects(ctx context.Context, names []string) ([]SecretProject, time.Time, error) {
	set := m.Policy.Get()
	tagged := taggedProjects(set, names)
	if len(tagged) == 0 {
		return nil, time.Time{}, nil
	}
	facts, err := m.collectProjectFacts(ctx, enrollmentRow{}, names, set)
	if err != nil {
		return nil, time.Time{}, err
	}
	var out []SecretProject
	for _, name := range names {
		if project := set.Secrets[name].Project; project != "" {
			out = append(out, SecretProject{Name: name, Project: project, Private: facts.states[project] != policy.ProjectPublic})
		}
	}
	return out, facts.asked, nil
}

// JudgeProject answers whether the model judge must leave the request of enrollmentID for name,
// signed with reason, to a person for a project's sake (judgeMayDecide): the secret's
// dispatch-project tag names a private project or a key Dispatch holds no project for, or the
// person rule (maySee) would hide the request from a reader who names no person, because the
// credential that asked names a private project (namedProjects) or an issue key its reason names
// is a private project's. The judge's own token names no person, so it may see no private
// project, and deciding such a request would grant in the name of an approver a private project's
// rule may hide it from. The decision checks the same rule again (applyDecisionAttempt).
//
// Its reads of Dispatch run under the judge's bound on Dispatch on the machine's clock
// (judgeDispatch), whatever ctx the caller passed: the judge's own Dispatch phase when the judge
// asks. A request a broker with this check creates names no more projects than
// record.CheckReasonProjects allows, so the judge, which runs as the request is created, meets no
// reason past that bound.
//
// A broker with no project-access client answers false for an untagged secret: such a broker
// loads no tagged secret (project-unchecked) and cannot know any project is private, so referring
// a request only because its credential or its reason names a project would change a deployment
// with nothing private and protect nothing. A request whose secret carries no tag, whose
// credential names no project and whose reason names no issue key answers false and asks Dispatch
// nothing (judge.Requests).
func (m *Machine) JudgeProject(ctx context.Context, enrollmentID, name, reason string) (bool, error) {
	ctx, cancel := m.judgeDispatch(ctx)
	defer cancel()
	set := m.Policy.Get()
	may, err := atDecision(ctx, m.Projects, func(ctx context.Context, _ bool) (bool, time.Time, error) {
		facts, err := m.collectProjectFacts(ctx, enrollmentRow{}, []string{name}, set)
		if err != nil || m.Projects == nil {
			return true, time.Time{}, err
		}
		enr, err := m.enrollment(ctx, enrollmentID)
		if err != nil {
			return false, time.Time{}, err
		}
		may, asked, err := m.judgeMayDecide(ctx, facts.states, m.namedProjects(enr), reason)
		return may, projectaccess.Oldest(facts.asked, asked), err
	})
	if err != nil {
		return false, err
	}
	return !may, nil
}

// privateProjects is the project of each of secrets that belongs to a private project.
func privateProjects(secrets []SecretProject) []string {
	var projects []string
	for _, p := range secrets {
		if p.Private {
			projects = append(projects, p.Project)
		}
	}
	return projects
}

// JudgeDispatchBound is how long the model judge may wait on Dispatch at one point of a run: its
// reads before the ask together — the policy check's (JudgePolicy), the project check's
// (JudgeProject) and the issue read's two GETs, which package judge's Dispatch phase holds under
// one JudgeDispatchOn, on the judge's clock — and, at the decision, the reads its approval makes
// before its transaction (applyDecisionAttempt). The ask read the reason may cite has a bound of
// its own of the same length (judge's dispatchBound), on the run's context. A read it cuts short
// hands the request to its person.
const JudgeDispatchBound = 5 * time.Second

// JudgeRowReserve is the part of a judge run's time no read of Dispatch may spend: JudgeDispatchOn
// ends that long before the run's end, so a read Dispatch is slow to answer fails while there is
// still time to write the run's request.judged row (judge.Runner.write).
const JudgeRowReserve = time.Second

// judgeDispatchKey marks a context JudgeDispatchOn made.
type judgeDispatchKey struct{}

// judgeDispatch is the judge's bound on Dispatch (JudgeDispatchOn) on the machine's clock
// (Machine.Clock), the wall clock when it is nil, for the run's end judgeRunEnd reads, so a test
// that hands the machine a clocktest.Fake moves the fake past the bound.
func (m *Machine) judgeDispatch(ctx context.Context) (context.Context, context.CancelFunc) {
	end, _ := judgeRunEnd(ctx)
	return JudgeDispatchOn(ctx, m.clock(), end)
}

// JudgeDispatchOn is the one bound the model judge's Dispatch phase and its decision's reads of
// Dispatch run under (the ask read has a bound of its own: judge's dispatchBound), armed on c for
// a run that ends at end on c: ctx, ended JudgeDispatchBound from c's now or JudgeRowReserve
// before end, whichever comes first, and marked so a test can tell each read of a run made under
// it (UnderJudgeDispatch) from one that bypassed it; a zero end is a run with no end of its own. A
// context already under the bound is answered as it is, so a read inside the judge's phase shares
// the phase's bound rather than starting one of its own. The run's end is given rather than read
// from ctx, because a context a clock other than the wall clock made need not report its deadline
// (a clocktest.Fake's does not). The judge's Dispatch phase is made here, on the judge's clock,
// and the machine's own reads for the judge on the machine's clock (Machine.judgeDispatch).
func JudgeDispatchOn(ctx context.Context, c clock.Clock, end time.Time) (context.Context, context.CancelFunc) {
	if UnderJudgeDispatch(ctx) {
		return ctx, func() {}
	}
	deadline := c.Now().Add(JudgeDispatchBound)
	if !end.IsZero() && end.Add(-JudgeRowReserve).Before(deadline) {
		deadline = end.Add(-JudgeRowReserve)
	}
	bounded, cancel := c.WithDeadline(ctx, deadline)
	return context.WithValue(bounded, judgeDispatchKey{}, true), cancel
}

// judgeRunEnd is the end of the judge's run ctx belongs to: ctx's deadline, which the run's caller
// sets (package judge's Consider, on the run's clock, the wall clock in a broker). It is read from
// the context and not from the machine's clock because a clock holds no end: the clock only
// measures how much of the run is left. A clocktest.Fake's deadline context, too, reports its
// parent's deadline, never its own.
func judgeRunEnd(ctx context.Context) (time.Time, bool) {
	return ctx.Deadline()
}

// UnderJudgeDispatch reports whether ctx is one JudgeDispatchOn made, the machine's judgeDispatch
// included, or derived from one.
func UnderJudgeDispatch(ctx context.Context) bool {
	marked, _ := ctx.Value(judgeDispatchKey{}).(bool)
	return marked
}

// maySee is the person rule over a row's parts: candidate projects and the reason, the project of
// each of whose issue keys (record.ReasonProjects) joins them. It is the one statement of whose
// request this is, for a person (mayDecide, maySeeRecord), for a session (hideFromSession) and for
// the model judge, which asks it with no person (judgeMayDecide). A word of a key's form that is no
// project ("SHA-256") joins them too, and Dispatch answers it as no project, which hides nothing.
// It sorts a list of its own: the caller's may be an enrollment's or an operator entry's, which
// nothing here owns.
//
// It answers beside a true when the oldest answer of Dispatch's it rests on was asked: every
// project shown, and every key Dispatch answered no project for. A false rests on one answer that
// hides the record, whatever its age, and is answered with no time. It decides nothing alone:
// each caller holds its age to atDecision's bound with the facts it read before it.
//
// Every project the reason names is asked, however many: a row whose reason names more than a new
// request may (record.CheckReasonProjects) was stored before that rule, or by a broker that holds
// no project-access client, and its reason is a private project's text as much as any other's. A
// reason is at most record.MaxReasonRunes (400) runes, and each issue key takes at least five of
// them with the rune that parts it from the next ("AB-1 "), so a stored reason names at most 80
// projects. They are asked MaySeeAtOnce at a time. Once an answer hides the row, no question not
// yet started is asked, since nothing it answers could show the row, and the row's wait on each
// question still in flight ends. Outside a list such a question ends with that wait; inside one, a
// question this row asked first goes on, on the list's clock (accessMemo.start), for the other
// rows that wait on it. So within one list each question is asked once however many rows ask it,
// a question a row asked before a project hid it included, and the list as a whole asks Dispatch
// at most MaySeeAtOnce questions at a time (withAccessMemo, access). Short of an answer that hides
// the row, every project is asked whatever ctx's state, so once ctx has ended a project the list or
// the client already holds an answer for is still answered, and only a question Dispatch would
// have to be asked now fails. The answer is deterministic whatever order
// the questions end in (maySeeAnswer): false when any project hides the row; else
// ErrProjectAccessUnavailable, with the failure of the first project in sorted order whose read
// failed or that no read answered, when there is one, an answer the client kept being an answer;
// else true.
// A question that panics is that project's failure (recoverRead), so the row fails closed.
func (m *Machine) maySee(ctx context.Context, login string, projects []string, reason string) (bool, time.Time, error) {
	if m.Projects == nil {
		return true, time.Time{}, nil
	}
	asking := slices.Concat(projects, record.ReasonProjects(reason))
	slices.Sort(asking)
	asking = slices.Compact(asking)
	person := record.CanonicalLogin(login)
	seens := make([]projectSeen, len(asking))
	ctx, hide := context.WithCancel(projectaccess.OrKept(ctx))
	defer hide()
	var hidden atomic.Bool
	slots := make(chan struct{}, MaySeeAtOnce)
	var wg sync.WaitGroup
	for i, project := range asking {
		slots <- struct{}{}
		if hidden.Load() {
			<-slots
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			defer recoverRead(m.logger(), &seens[i].err)
			answer, err := m.access(ctx, project, person)
			var missing *projectaccess.ProjectNotFoundError
			switch {
			case errors.As(err, &missing):
				seens[i] = projectSeen{answered: true, asked: missing.AskedAt}
			case errors.Is(err, projectaccess.ErrProjectNotFound):
				seens[i] = projectSeen{answered: true}
			case err != nil:
				seens[i] = projectSeen{err: err}
			case !answer.Visible:
				seens[i] = projectSeen{answered: true, hidden: true}
				hidden.Store(true)
				hide()
			default:
				seens[i] = projectSeen{answered: true, asked: answer.AskedAt}
			}
		}()
	}
	wg.Wait()
	return maySeeAnswer(seens)
}

// projectSeen is what maySee learned of one of a row's projects. answered is set by a read
// Dispatch answered: the project shown or hidden, or no such project, whose absence hides nothing;
// err by a read that failed. The zero projectSeen is a project no read answered, which fails
// closed (maySeeAnswer): maySee stops asking only once a project hides the row, and a loop that
// stopped before a project for any other reason can never show the row for want of its answer.
type projectSeen struct {
	answered bool
	hidden   bool
	asked    time.Time
	err      error
}

// maySeeAnswer is maySee's answer over what it learned of each project of the row (seens, in
// sorted order): false when any project hides the row; else ErrProjectAccessUnavailable, with the
// first project in that order whose read failed or that no read answered; else true, beside the
// oldest time an answer it rests on was asked.
func maySeeAnswer(seens []projectSeen) (bool, time.Time, error) {
	if slices.ContainsFunc(seens, func(s projectSeen) bool { return s.hidden }) {
		return false, time.Time{}, nil
	}
	var asked time.Time
	for _, s := range seens {
		switch {
		case s.err != nil:
			return false, time.Time{}, fmt.Errorf("%w: %v", ErrProjectAccessUnavailable, s.err)
		case !s.answered:
			return false, time.Time{}, fmt.Errorf("%w: no read answered for one of the row's projects", ErrProjectAccessUnavailable)
		}
		asked = projectaccess.Oldest(asked, s.asked)
	}
	return true, asked, nil
}

// MaySeeAtOnce is how many of one row's projects maySee asks Dispatch about at once, and how many
// questions one list asks Dispatch at once (withAccessMemo): record.MaxReasonProjects (16), the
// most projects a new request's reason may name on a broker that checks projects. Such a reason is
// asked in one round, and the densest reason a stored request can carry, 80 projects, in five:
// half a second while Dispatch takes 100 ms an answer, against the 5 seconds Dispatch's Inbox
// gives the broker for a whole list, where 80 questions one at a time took 8. The broker's client
// of Dispatch keeps as many idle connections to it (cmd/cipherd's projectAccessHTTPClient), so a
// round reuses the connections the round before it opened.
const MaySeeAtOnce = record.MaxReasonProjects

// accessMemoKey marks a context withAccessMemo made.
type accessMemoKey struct{}

// accessMemo is the answers of Dispatch's one list read was given, by project and person, so the
// list asks each question once however many of its rows ask it, at once or one after another:
// maySee's project reads alone, the questions a stored reason's 80 projects multiply. The client's
// own cache (projectaccess.CacheTTL) answers a question asked again too, but keeps no answer once
// it holds 4,096, which about 50 readers of one row naming 80 projects fill; this holds every
// answer of the list for the list's own life, and no longer. list is the list's clock, which every
// question the memo asks runs on (start). slots holds the list to MaySeeAtOnce questions of
// Dispatch at a time, whichever of its rows ask them: a slot is held only while a question is in
// flight, and a row waiting on another row's question holds none, so a project Dispatch does not
// answer holds one slot however many rows name it, and costs the list only those rows. joined, nil
// but in a test, is called each time a read is about to wait on a question another read asked, so
// a test can ask its next question once the waiters wait, as projectaccess.Client's joined is.
type accessMemo struct {
	list    context.Context
	mu      sync.Mutex
	entries map[accessMemoQuestion]*accessMemoEntry
	slots   chan struct{}
	joined  func()
}

type accessMemoQuestion struct{ project, person string }

// accessMemoEntry is one question's answer, written once by the read that asks it and read by
// every other once done is closed. cut is a read that failed once its context had ended, the
// list's clock or, for a read that started on an ended context, its own: its error is that read's,
// never another row's answer, so the next read asks again.
type accessMemoEntry struct {
	done   chan struct{}
	answer projectaccess.Answer
	err    error
	cut    bool
}

// withAccessMemo is ctx carrying a memo of its own for maySee's questions (access), whose questions
// run on ctx, the list's clock: the pending list and the grant list each read their rows under
// one, made on the clock of the reader's own rows (listOwnRowsBound).
func withAccessMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, accessMemoKey{}, &accessMemo{list: ctx, entries: map[accessMemoQuestion]*accessMemoEntry{}, slots: make(chan struct{}, MaySeeAtOnce)})
}

// access is m.Projects.Access, answered from ctx's memo where it holds the question, and kept
// there once asked. A question a read is already asking is waited for rather than asked twice.
// The read that asks a question first starts it on the list's clock rather than on ctx (start),
// and waits for it as every other read does, so a row whose context ends, because a project hid
// it or its own clock ran out, ends its own wait and no question another row waits on: each
// question is asked once for the list. A kept answer older than projectaccess.CacheTTL is asked
// again, as is one cut short (accessMemoEntry.cut), so atDecision's second collection reads afresh
// exactly what aged; a kept failure stands for the list, so a project Dispatch could not answer
// for leaves off every row naming it at the cost of one read, and no other row. Once the list's
// clock has ended, a question the memo does not hold answered is not asked of Dispatch at all,
// whatever the state of ctx (start): a question is cut short only by that end, so a read that
// finds one cut asks no second question.
func (m *Machine) access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	memo, _ := ctx.Value(accessMemoKey{}).(*accessMemo)
	if memo == nil {
		return m.Projects.Access(ctx, project, person)
	}
	question := accessMemoQuestion{project: project, person: person}
	for {
		memo.mu.Lock()
		entry, held := memo.entries[question]
		if !held {
			entry = &accessMemoEntry{done: make(chan struct{})}
			memo.entries[question] = entry
			memo.mu.Unlock()
			if !memo.start(ctx, m.logger(), m.Projects, question, entry) {
				entry.settle(m.logger(), func() (projectaccess.Answer, error) { return m.Projects.Access(ended(ctx), project, person) }, func(err error) bool { return err != nil })
				return entry.answer, entry.err
			}
			if !entry.wait(ctx) {
				return projectaccess.Answer{}, ctx.Err()
			}
			return entry.answer, entry.err
		}
		memo.mu.Unlock()
		if memo.joined != nil {
			memo.joined()
		}
		if !entry.wait(ctx) {
			return projectaccess.Answer{}, ctx.Err()
		}
		if !entry.cut && !projectaccess.Stale(m.Projects, answeredAt(entry.answer, entry.err)) {
			return entry.answer, entry.err
		}
		memo.mu.Lock()
		if memo.entries[question] == entry {
			delete(memo.entries, question)
		}
		memo.mu.Unlock()
	}
}

// start asks question, once it holds one of the list's MaySeeAtOnce slots, in a goroutine of its
// own that gives the slot back once the answer is in, and answers whether it did; a panic in the
// question is logged on log (settle). The question carries ctx's values, projectaccess.Fresh's
// mark among them, and ends with the list's clock (memo.list), at its deadline or when the list's
// caller goes away, and never with ctx alone. It starts nothing once ctx or the list's clock has
// ended, before or while it waits for a slot. The list's own end is read apart from ctx's: a
// list's clock cancels the contexts derived from it one after another, so a row's ctx can still
// read as live just after the clock has ended, and the question it would start then would reach
// Dispatch before onList's cancel, which runs on a goroutine of its own, ends it.
func (memo *accessMemo) start(ctx context.Context, log *slog.Logger, a projectaccess.Access, question accessMemoQuestion, entry *accessMemoEntry) bool {
	if ctx.Err() != nil || memo.list.Err() != nil {
		return false
	}
	select {
	case memo.slots <- struct{}{}:
	case <-ctx.Done():
		return false
	case <-memo.list.Done():
		return false
	}
	if memo.list.Err() != nil {
		<-memo.slots
		return false
	}
	asking, cancel := memo.onList(ctx)
	go func() {
		defer func() { <-memo.slots }()
		defer cancel()
		entry.settle(log, func() (projectaccess.Answer, error) { return a.Access(asking, question.project, question.person) }, func(err error) bool { return err != nil && asking.Err() != nil })
	}()
	return true
}

// onList is a context carrying ctx's values that ends when the list's clock does (memo.list): at
// its deadline, or when the list's caller goes away. ctx's own end, or its cancel, ends it not.
func (memo *accessMemo) onList(ctx context.Context) (context.Context, context.CancelFunc) {
	asking, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(memo.list, cancel)
	if end, ok := memo.list.Deadline(); ok {
		var cancelAt context.CancelFunc
		asking, cancelAt = context.WithDeadline(asking, end)
		return asking, func() { stop(); cancelAt(); cancel() }
	}
	return asking, func() { stop(); cancel() }
}

// ended is a context carrying ctx's values that has already ended, for a read that must ask
// Dispatch nothing: the client answers it from its cache, or fails at once.
func ended(ctx context.Context) context.Context {
	done, cancel := context.WithCancel(ctx)
	cancel()
	return done
}

// settle writes entry's answer from ask, cut when cut says its error is, and closes done however
// ask ends: a panic in ask is the entry's error, logged on log (recoverRead), so every row waiting
// on it fails closed at once rather than waiting out its clock.
func (entry *accessMemoEntry) settle(log *slog.Logger, ask func() (projectaccess.Answer, error), cut func(error) bool) {
	defer close(entry.done)
	defer recoverRead(log, &entry.err)
	entry.answer, entry.err = ask()
	entry.cut = cut(entry.err)
}

// wait reports whether entry's answer is in, waiting for it while ctx lasts. An answer already in
// is taken whatever ctx's state.
func (entry *accessMemoEntry) wait(ctx context.Context) bool {
	select {
	case <-entry.done:
		return true
	default:
	}
	select {
	case <-entry.done:
		return true
	case <-ctx.Done():
		return false
	}
}

// slot takes one of the list's MaySeeAtOnce questions of Dispatch, waiting while ctx lasts, and
// answers its release. Once ctx has ended it takes none, since a read on an ended context answers
// only from the client's cache, or fails at once. A nil memo, a read outside any list, takes none.
func (memo *accessMemo) slot(ctx context.Context) (release func()) {
	if memo == nil {
		return func() {}
	}
	select {
	case memo.slots <- struct{}{}:
		return func() { <-memo.slots }
	case <-ctx.Done():
		return func() {}
	}
}

// states is m.Projects.States within ctx's list's MaySeeAtOnce (withAccessMemo), so the rows a
// list reads at once ask Dispatch at most that many questions at a time between them.
func (m *Machine) states(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	memo, _ := ctx.Value(accessMemoKey{}).(*accessMemo)
	defer memo.slot(ctx)()
	return m.Projects.States(ctx, projects)
}

// answeredAt is when the question an access answer or error answers was asked: zero for a failure
// and for a source that keeps no clock, neither of which ages.
func answeredAt(answer projectaccess.Answer, err error) time.Time {
	var missing *projectaccess.ProjectNotFoundError
	switch {
	case err == nil:
		return answer.AskedAt
	case errors.As(err, &missing):
		return missing.AskedAt
	}
	return time.Time{}
}

// judgeMayDecide is the model judge's project rule, the one its run checks before the model
// (JudgeProject) and its decision checks again before the transaction (decisionFacts). states is
// what Dispatch holds of each project the request's secrets are tagged with, and of those alone,
// and named the projects its credential names; the request is the judge's only when each tagged
// project is public and the person rule shows it to a reader naming no person, which Dispatch
// answers by visibility alone. The judge's own token names no person, so it may see no private
// project. It answers maySee's time beside its answer, and no time for a state that refers it.
func (m *Machine) judgeMayDecide(ctx context.Context, states map[string]policy.ProjectState, named []string, reason string) (bool, time.Time, error) {
	for _, state := range states {
		if state != policy.ProjectPublic {
			return false, time.Time{}, nil
		}
	}
	return m.maySee(ctx, "", named, reason)
}

// namedProjects is the projects e's credential names: a person's session's enrollment list, the
// project a pod's operator entry maps its account to, or the one a machine's fleet maps to
// (credentialProjects). It is the one source every reader uses — the release (projectFacts), the
// decision (mayDecide), the record a person reads (ReadRecord) and both approver lists — so the
// path that releases a secret and the path that shows a request cannot disagree on whose it is:
// a service's pod's enrollment row names no project of its own, and reading that column alone
// showed a private project's pod requests to everyone.
func (m *Machine) namedProjects(e enrollmentRow) []string {
	_, named := m.credentialProjects(m.principalOf(e), e)
	return named
}

// credentialsProjects is the projects the credentials a request has had name: asked, the
// enrollment that asked, which the append-only record names, and current, the one the request
// hangs off now, which an adoption rewrites. Every reader of whose request this is reads both —
// the pending list, the record's page, the grant list and the decision (decisionFacts) — so
// a person either would hide the request from neither sees nor decides it. Each project appears
// once, in the order asked then current name them.
func (m *Machine) credentialsProjects(asked, current enrollmentRow) []string {
	var projects []string
	for _, p := range slices.Concat(m.namedProjects(asked), m.namedProjects(current)) {
		if !slices.Contains(projects, p) {
			projects = append(projects, p)
		}
	}
	return projects
}

// mayDecide is the approve path's person rule (maySee), read before its transaction: the record's
// tagged secrets under set, the projects the credentials it has had name (credentialsProjects),
// and its reason. It answers maySee's time beside its answer.
func (m *Machine) mayDecide(ctx context.Context, login string, facts projectFacts, sessionProjects []string, reason string) (bool, time.Time, error) {
	var projects []string
	for project, state := range facts.states {
		if state == policy.ProjectPrivate {
			projects = append(projects, project)
		}
	}
	return m.maySee(ctx, login, append(projects, sessionProjects...), reason)
}

// decisionFacts is what the approve path reads of Dispatch for recordID before its transaction:
// the state of each project the request's names are tagged with and the projects its credential
// may still name (projectFacts), which the transaction's evaluation reads, and whether who may
// decide the record at all. A person may when the person rule shows them the record (mayDecide),
// to approve it or to refuse it. The model judge's grant may when the request is still of no
// private project (judgeMayDecide, over the tagged projects' states alone, the ones its run's check
// read), which its run checked before the model, and which a project turning private during the
// run or an adoption by an enrollment naming a private project can have changed since; the judge's
// refusal does not come here (applyDecisionAttempt). Both rules read the projects of two
// credentials: the one the request hangs off now, which an adoption rewrites, and the one that
// asked, which the append-only record names and the pending lists and the approval page read, so a
// request either of them would hide from a reader is one that reader does not decide. For the
// judge every read is under the judge's bound on Dispatch (judgeDispatch), so a slow Dispatch
// leaves the run the time its row needs, and asked of Dispatch afresh (projectaccess.Fresh): the
// run's own check filled the cache well inside projectaccess.CacheTTL, and an answer read back
// from it could not show a change made since. The facts and the rule's own reads are one
// decision, held to atDecision's bound together.
// A refusal of the judge is record.ErrNotApprover. A person's, for a record they may not see, is
// pgx.ErrNoRows alone, the answer every read of the record gives them (HideUnseen) and an id no
// record has gives anyone: so the page that decides tells them "no such record"
// (approval.Page.decide) whatever order its checks are in, and adds no refusal code to the address
// it sends them to, which would say the record exists.
func (m *Machine) decisionFacts(ctx context.Context, recordID string, who decider, pre rowFacts, set *policy.Set) (projectFacts, error) {
	ctx, cancel := m.decisionReads(ctx, who)
	defer cancel()
	type decided struct {
		facts projectFacts
		may   bool
	}
	got, err := atDecision(ctx, m.Projects, func(ctx context.Context, _ bool) (decided, time.Time, error) {
		facts, err := m.collectProjectFacts(ctx, pre.holder, pre.names, set)
		if err != nil {
			return decided{}, time.Time{}, err
		}
		named := pre.sessionProjects
		var may bool
		var asked time.Time
		if who.isJudge() {
			tagged := make(map[string]policy.ProjectState)
			for _, project := range taggedProjects(set, pre.names) {
				tagged[project] = facts.states[project]
			}
			may, asked, err = m.judgeMayDecide(ctx, tagged, named, pre.reason)
		} else {
			may, asked, err = m.mayDecide(ctx, who.login, facts, named, pre.reason)
		}
		return decided{facts: facts, may: may}, projectaccess.Oldest(facts.asked, asked), err
	})
	switch {
	case err != nil:
		return projectFacts{}, err
	case got.may:
		return got.facts, nil
	case who.isJudge():
		return projectFacts{}, fmt.Errorf("%w: the request now belongs to a private project, which the model judge leaves to a person", record.ErrNotApprover)
	}
	return projectFacts{}, pgx.ErrNoRows
}

// decisionReads is the context a decision reads Dispatch on before its transaction: for the model
// judge, under the judge's one bound on Dispatch on the machine's clock (judgeDispatch) and asked
// afresh (projectaccess.Fresh), since its run's own check filled the cache well inside
// projectaccess.CacheTTL; for a person, ctx itself. A context already under that bound keeps it
// (UnderJudgeDispatch), so applyDecisionAttempt's reads and decisionFacts' share one.
func (m *Machine) decisionReads(ctx context.Context, who decider) (context.Context, context.CancelFunc) {
	if !who.isJudge() {
		return ctx, func() {}
	}
	bounded, cancel := m.judgeDispatch(ctx)
	return projectaccess.Fresh(bounded), cancel
}

// maySeeRecord is the person rule over a record or a grant for login: every private project among
// the tagged secrets its names carry under the live policy, the projects its credentials name
// (sessionProjects), and the project of every Dispatch issue key its reason names. A person
// outside one of them may neither read the row nor decide it, since its names and its reason are
// that project's. A project Dispatch does not hold hides nothing, so a word of a key's form that is
// no project ("SHA-256") hides nothing and hides no key after it. A row touching no project asks
// Dispatch nothing, and a broker with no project-access client hides nothing, since it serves no
// tagged secret and enrolls no session naming a project. An error is ErrProjectAccessUnavailable:
// whether login may see the row is unknown, and a caller shows it to nobody until Dispatch answers.
// Both approver lists read it, and HideUnseen and hideUnseenGrant through seenSecrets. The names'
// projects and the person rule's reads are one decision, held to atDecision's bound.
func (m *Machine) maySeeRecord(ctx context.Context, login string, names, sessionProjects []string, reason string) (bool, error) {
	_, may, err := m.seenSecrets(ctx, login, names, sessionProjects, reason)
	return may, err
}

// seenSecrets is maySeeRecord answering beside its decision the project of each of names it
// decided on (secretProjects): the one policy version the rule read the names' tags from, and the
// answers of Dispatch's it read their states from. A reader that shows the row (ReadRecordFor)
// shows these and reads the policy no second time, so a tag the policy gained after the rule read
// it never reaches a person the rule did not check it for.
func (m *Machine) seenSecrets(ctx context.Context, login string, names, sessionProjects []string, reason string) ([]SecretProject, bool, error) {
	type seen struct {
		secrets []SecretProject
		may     bool
	}
	got, err := atDecision(ctx, m.Projects, func(ctx context.Context, _ bool) (seen, time.Time, error) {
		secrets, asked, err := m.secretProjects(ctx, names)
		if err != nil {
			return seen{}, time.Time{}, err
		}
		may, at, err := m.maySee(ctx, login, append(privateProjects(secrets), sessionProjects...), reason)
		return seen{secrets: secrets, may: may}, projectaccess.Oldest(asked, at), err
	})
	return got.secrets, got.may, err
}
