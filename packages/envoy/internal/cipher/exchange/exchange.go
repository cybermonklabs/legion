package exchange

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/oidc"
)

var (
	ErrNoEntry              = errors.New("exchange: no entry lists this identity")
	ErrTwoEntries           = errors.New("exchange: two entries list this identity")
	ErrIssuerNotNamed       = errors.New("exchange: the identity's entry does not name the issuer of its token")
	ErrNoPodBinding         = errors.New("exchange: the subject token is bound to no pod")
	ErrSessionMismatch      = errors.New("exchange: the request names a session the entry does not fix")
	ErrSessionRequired      = errors.New("exchange: the request names no session and the entry fixes none")
	ErrSessionNotChosen     = errors.New("exchange: the request names no session and the entry fixes several")
	ErrSessionInvalid       = errors.New("exchange: the request names an unusable session")
	ErrClaimMissing         = errors.New("exchange: the subject token carries no such claim")
	ErrEmailNotVerified     = errors.New("exchange: the subject token's email address is not verified")
	ErrNotInDomain          = errors.New("exchange: the person's Google account is not in the sign-in domain")
	ErrNoActorToken         = errors.New("exchange: the person's token came with no machine acting for them")
	ErrNoComputeEngine      = errors.New("exchange: the subject token carries no Compute Engine claims")
	ErrMachineNotAllowed    = errors.New("exchange: the machine is not one the entry allows")
	ErrSessionFixed         = errors.New("exchange: the entry fixes the session name its tokens carry")
	ErrProjectsFixed        = errors.New("exchange: the request names projects other than the one its entry gives")
	ErrProjectsNoPerson     = errors.New("exchange: a token that names no person names no project")
	ErrRestrictedOneProject = errors.New("exchange: a restricted member's machine login names exactly one project")
	ErrRestrictedSignIn     = errors.New("exchange: a restricted member's Dispatch sign-in is given no token")
	ErrApproverKindUnknown  = errors.New("exchange: the machine login's approver is of no member kind the decision was told")
)

type ApproverKind int

const (
	ApproverUnknown ApproverKind = iota
	ApproverUnrestricted
	ApproverRestricted
)

const RestrictedLifetime = 270 * time.Second

const MaxSessionBytes = 200

type ProjectScope int

const (
	ProjectScopeUnset ProjectScope = iota
	ProjectScopeNamed
	ProjectScopePerson
	ProjectScopeNone
	ProjectScopeResults
	ProjectScopePublic
	// ProjectScopeDeploys is a token that may record deploys and nothing else: it names a deploy
	// entry's workflow as its service, no person and no project, and holds the OAuth scope
	// oauthwire.ScopeDeploys, which a resource server lists its routes for as it lists
	// ProjectScopeResults'. It is issued only to a deploy entry's pinned reusable recorder
	// (BROKER_EXCHANGE_DEPLOY_WORKFLOWS).
	ProjectScopeDeploys
)

func (s ProjectScope) String() string {
	switch s {
	case ProjectScopeNamed:
		return "the one project it is held to"
	case ProjectScopePerson:
		return "the projects its person may see that it names"
	case ProjectScopeNone:
		return "no project: reads only"
	case ProjectScopeResults:
		return "one named project's results only"
	case ProjectScopePublic:
		return "every public project and the private projects its entry names"
	case ProjectScopeDeploys:
		return "deploy records only"
	default:
		return "no project scope"
	}
}

type Claims struct {
	Session                     string
	Person                      string
	Service                     string
	Scope                       ProjectScope
	Projects                    []string
	Consented                   []string
	Job                         bool
	LegionStatus                bool
	IssueCreate                 bool
	Principal                   string
	Instance                    string
	PersonPod                   bool
	SandboxUID                  string
	Fleet                       string
	Actor                       string
	CI                          *oauthwire.CIRun
	Lifetime                    time.Duration
	PriorRegistrationAnnotation string
}

type Reservation struct {
	Session   string
	Principal string
}

type Listing struct {
	Where, Principal, Person, Project, Service string
	Session                                    FixedSessions
	OtherPersons                               []string
	Job                                        JobProjects
	Issuers                                    []string
}

// FixedSessions is the session an exchange entry fixes, "" for an entry that fixes none, or the
// several a pod's job entry fixes, joined by ">". No session name holds a ">" (ValidSession), so a
// broker that does not read the list refuses to start on it rather than take it for one name.
type FixedSessions string

// Names is each session s fixes, in the entry's order.
func (s FixedSessions) Names() []string {
	if s == "" {
		return nil
	}
	return strings.Split(string(s), ">")
}

// String is the sessions as a refusal names them.
func (s FixedSessions) String() string { return strings.Join(s.Names(), " or ") }

// Resolve is the session a trade of identity, whose entry fixes s, writes under when it names
// named: ResolveSession's answer, but one of several fixed sessions only where the trade names it.
func (s FixedSessions) Resolve(named, identity string) (string, error) {
	names := s.Names()
	switch {
	case len(names) < 2:
		return ResolveSession(string(s), named, identity)
	case named == "":
		return "", fmt.Errorf("%w: %s's tokens name the session %s", ErrSessionNotChosen, identity, s)
	case !slices.Contains(names, named):
		return "", fmt.Errorf("%w: %s's tokens name the session %s", ErrSessionMismatch, identity, s)
	}
	return named, nil
}

func EntryFields(text string, want int) ([]string, bool) {
	fields := strings.SplitN(text, "=", want)
	switch len(fields) {
	case want:
		return fields, true
	case want - 1:
		return append(fields, ""), true
	}
	return nil, false
}

func EntryIssuerFields(text string, want int) (fields, names []string, ok bool) {
	fields, ok = EntryFields(text, want)
	if !ok {
		return nil, nil, false
	}
	session := fields[want-1]
	last := strings.LastIndexByte(session, '=')
	switch {
	case last < 0:
		return fields, nil, true
	case last == len(session)-1:
		return nil, nil, false
	}
	fields[want-1] = session[:last]
	return fields, strings.Split(session[last+1:], ","), true
}

type Set struct {
	reservations []Reservation
	mapped       map[string]mapping
	listed       map[string]Listing
	named        map[string]int
}

type mapping struct {
	person   string
	projects []string
}

func mappingOf(person, project string, job JobProjects) mapping {
	switch {
	case job.Listed():
		return mapping{projects: job.Projects()}
	case project == "":
		return mapping{person: person}
	}
	return mapping{person: person, projects: []string{project}}
}

func NewSet(listings []Listing) (*Set, error) {
	set := &Set{mapped: make(map[string]mapping, len(listings)), listed: make(map[string]Listing, len(listings)), named: map[string]int{}}
	fixedBy := map[string]string{}
	for _, listing := range listings {
		if other, listed := set.listed[listing.Principal]; listed {
			return nil, fmt.Errorf("exchange: %s: %s lists the same identity, and one identity has one entry", listing.Where, other.Where)
		}
		for _, session := range listing.Session.Names() {
			if other, fixed := fixedBy[session]; fixed {
				return nil, fmt.Errorf("exchange: %s: %s fixes the session %q too, and one name belongs to one identity", listing.Where, other, session)
			}
			fixedBy[session] = listing.Where
			set.reservations = append(set.reservations, Reservation{Session: session, Principal: listing.Principal})
		}
		listing.Issuers = slices.Clone(listing.Issuers)
		listing.OtherPersons = slices.Clone(listing.OtherPersons)
		set.listed[listing.Principal] = listing
		set.mapped[listing.Principal] = mappingOf(listing.Person, listing.Project, listing.Job)
		set.name(listing.Person)
		for _, person := range listing.OtherPersons {
			set.name(person)
		}
	}
	return set, nil
}

func (s *Set) Reservations() []Reservation {
	return slices.Clone(s.reservations)
}

func (s *Set) MappedProjects(principal string) (person string, projects []string, ok bool) {
	if s == nil {
		return "", nil, false
	}
	entry, listed := s.mapped[principal]
	if !listed {
		return "", nil, false
	}
	return entry.person, slices.Clone(entry.projects), true
}

// MappedProjectsFrom is MappedProjects while principal's entry names issuer: the same account name
// in another cluster is another ServiceAccount.
func (s *Set) MappedProjectsFrom(principal, issuer string) (person string, projects []string, ok bool) {
	if listing, listed := s.Listed(principal); !listed || !oidc.NamesIssuer(listing.Issuers, issuer) {
		return "", nil, false
	}
	return s.MappedProjects(principal)
}

func (s *Set) Listed(principal string) (Listing, bool) {
	if s == nil {
		return Listing{}, false
	}
	listing, ok := s.listed[principal]
	return listing, ok
}

func (s *Set) name(person string) {
	if person = record.CanonicalLogin(person); person != "" {
		s.named[person]++
	}
}

func (s *Set) EntriesNaming(person string) int {
	if s == nil {
		return 0
	}
	return s.named[record.CanonicalLogin(person)]
}

func EntryProjects(identity, project string, asked []string) ([]string, error) {
	if project == "" {
		if len(asked) == 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %s's entry names no project, and the request named %s",
			ErrProjectsFixed, identity, oauthwire.JoinProjects(asked))
	}
	if len(asked) == 0 || (len(asked) == 1 && asked[0] == project) {
		return []string{project}, nil
	}
	return nil, fmt.Errorf("%w: %s writes the project %s that its entry names, and the request named %s",
		ErrProjectsFixed, identity, project, oauthwire.JoinProjects(asked))
}

func jobProjects(identity string, job JobProjects, asked []string) ([]string, error) {
	listed := job.Projects()
	for _, key := range asked {
		if !slices.Contains(listed, key) {
			return nil, fmt.Errorf("%w: %s's entry gives its token the projects %s, and the request named %s, which that list does not name",
				ErrProjectsFixed, identity, job, key)
		}
	}
	return listed, nil
}

func (c *Claims) Grant(identity, service, person, project string, job JobProjects, asked []string) error {
	var err error
	if job.Listed() {
		c.Job, c.Service, c.Scope = true, service, job.Scope()
		c.Projects, err = jobProjects(identity, job, asked)
	} else {
		c.Person, c.Scope = person, ProjectScopeNamed
		if person == "" {
			c.Service = service
		}
		c.Projects, err = EntryProjects(identity, project, asked)
	}
	return err
}

func CheckGrant(where, person, project string, job JobProjects, session FixedSessions, account bool) error {
	if job.Listed() {
		if person != "" || project != "" {
			return fmt.Errorf("exchange: %s: the entry names the job list %s beside a person or a project (person %q, project %q); an entry names a person and its project, or a job list, and never both", where, job, person, project)
		}
	} else {
		if !(account && project == "") && strings.TrimSpace(project) == "" {
			return fmt.Errorf("exchange: %s: the project is required, since the minted token names one project; an entry names a person and its project, or a job list", where)
		}
		if project != "" {
			if err := oauthwire.ValidProjects([]string{project}); err != nil {
				return fmt.Errorf("exchange: %s: the entry's project %v", where, err)
			}
		}
		switch {
		case account && person == "" && project != "":
			return fmt.Errorf("exchange: %s: an account entry names no person only when it names no project either: an entry that names a project names its person, so no account entry's token that names a project is personless", where)
		case !(account && person == "") && strings.TrimSpace(person) == "":
			return fmt.Errorf("exchange: %s: the person is required, since a token acts for someone unless its entry names a job list", where)
		}
	}
	names := session.Names()
	if len(names) > 1 && !(account && job.Listed()) {
		names = []string{string(session)}
	}
	for i, name := range names {
		switch {
		case PersonPodNamed(name):
			return fmt.Errorf("exchange: %s names a session %s", where, PersonPodSessionRule)
		case !ValidSession(name):
			return fmt.Errorf("exchange: %s: %s", where, SessionRule)
		case slices.Contains(names[:i], name):
			return fmt.Errorf("exchange: %s: the entry fixes the session %q twice; list each session once", where, name)
		}
	}
	return nil
}

func (s *Set) Machine(credential, approver, session string, projects []string, kind ApproverKind, consented *[]string) (Claims, error) {
	if strings.TrimSpace(credential) == "" {
		return Claims{}, fmt.Errorf("%w: the subject token names no machine credential id, so it is not a machine login's token", ErrClaimMissing)
	}
	if strings.TrimSpace(approver) == "" {
		return Claims{}, fmt.Errorf("%w: the machine credential records no approver to act for", ErrClaimMissing)
	}
	name, err := ResolveSession("", session, approver)
	if err != nil {
		return Claims{}, err
	}
	principal := PersonPrincipal(approver)
	if consented != nil {
		principal = oauthwire.ConsentedPrincipal(approver, credential)
	}
	claims := Claims{Session: name, Person: approver, Projects: slices.Clone(projects), Principal: principal}
	switch kind {
	case ApproverUnrestricted:
		claims.Scope = ProjectScopePerson
	case ApproverRestricted:
		if consented != nil {
			return Claims{}, fmt.Errorf("%w: %s is a restricted member, whose machine's token is held to one project, and a Dispatch sign-in acts in every project its person may reach; sign in to Dispatch in a browser instead",
				ErrRestrictedSignIn, approver)
		}
		if len(projects) != 1 {
			return Claims{}, fmt.Errorf("%w: %s is a restricted member, who sees only the projects that name them, and the trade asked for %d; set AGENT_SECRETS_PROJECTS to the one project this session works on",
				ErrRestrictedOneProject, approver, len(projects))
		}
		claims.Scope, claims.Lifetime = ProjectScopeNamed, RestrictedLifetime
	default:
		return Claims{}, fmt.Errorf("%w: %s's machine login was decided with member kind %d", ErrApproverKindUnknown, approver, int(kind))
	}
	if consented != nil {
		claims.Consented = make([]string, len(*consented))
		copy(claims.Consented, *consented)
	}
	return claims, nil
}

func PersonPrincipal(person string) string { return "person:" + person }

func LaunchedBy(accountPrincipal, launcher string) string {
	return accountPrincipal + " launched-by " + launcher
}

func BoundToPod(accountPrincipal, podUID, person string) string {
	return accountPrincipal + " pod-uid " + podUID + " person " + person
}

var SessionRule = fmt.Sprintf("a session name is printable, carries no whitespace, '*' or '>', and is at most %d bytes", MaxSessionBytes)

func ResolveSession(fixed, named, identity string) (string, error) {
	if PersonPodNamed(fixed) || PersonPodNamed(named) {
		return "", fmt.Errorf("%w: %s named a session %s", ErrSessionInvalid, identity, PersonPodSessionRule)
	}
	if fixed != "" {
		if named != "" && named != fixed {
			return "", fmt.Errorf("%w: %s's tokens name the session %s", ErrSessionMismatch, identity, fixed)
		}
		return fixed, nil
	}
	if named == "" {
		return "", fmt.Errorf("%w: %s is listed with no session of its own, so the request names one", ErrSessionRequired, identity)
	}
	if !ValidSession(named) {
		return "", fmt.Errorf("%w: %s named a session of %d bytes; %s", ErrSessionInvalid, identity, len(named), SessionRule)
	}
	if DaemonNamed(named) {
		return "", fmt.Errorf("%w: %s named a session %s", ErrSessionInvalid, identity, DaemonSessionRule)
	}
	return named, nil
}

const PersonPodSessionRule = "that opens " + oauthwire.PersonPodSessionPrefix + ", which the broker gives a person's pod alone, named for that pod's UID, so no caller states one for itself"

func PersonPodNamed(name string) bool {
	return strings.HasPrefix(name, oauthwire.PersonPodSessionPrefix)
}

const DaemonSessionRule = "that opens " + oauthwire.LegionDaemonSessionPrefix + ", which only a Legion daemon's own entry fixes, so no request names one for itself"

func DaemonNamed(name string) bool {
	return strings.HasPrefix(name, oauthwire.LegionDaemonSessionPrefix)
}

func ValidSession(name string) bool {
	return !PersonPodNamed(name) && validSessionSyntax(name)
}

func ValidPersonPodSession(name string) bool {
	return PersonPodNamed(name) && len(name) > len(oauthwire.PersonPodSessionPrefix) && validSessionSyntax(name)
}

// ValidStoredSession reports whether name is a session name some writer of the broker may store: a
// name ValidSession takes, or a person's pod's broker-generated name (ValidPersonPodSession). Every
// writer refuses any other, so a stored name it refuses was written before those refusals.
func ValidStoredSession(name string) bool {
	return ValidSession(name) || ValidPersonPodSession(name)
}

// ReceiptSessionRule is the part of ReceiptSession's rule that ValidStoredSession does not hold, in
// words, for a refusal.
const ReceiptSessionRule = "it holds no '.', is not takeover and does not open " + contracts.TaskSubagentPrefix + ", since the broker sends that session its receipts through Envoy's listener, which refuses each of those as a target"

// ReceiptSession is the rule for storing a session name: every writer of the broker stores, for an
// enrollment or a request, only a name it takes. It takes a name some writer of the broker may
// store (ValidStoredSession) that Envoy's listener takes as the target of the broker's receipt
// (contracts.ServiceSendTarget). A broker with BROKER_ENVOY_WAKE_LANE set sends its receipts on a
// lane that takes fewer names (package wake), so on that broker a name this rule takes can still
// get no receipt.
func ReceiptSession(name string) bool {
	return ValidStoredSession(name) && contracts.ServiceSendTarget(name)
}

func validSessionSyntax(name string) bool {
	if name == "" || len(name) > MaxSessionBytes || !utf8.ValidString(name) || strings.ContainsAny(name, "*>") {
		return false
	}
	for _, r := range name {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func ClaimString(token map[string]any, name string) (string, error) {
	value, present := token[name]
	if !present {
		return "", fmt.Errorf("%w: the subject token carries no %s claim", ErrClaimMissing, name)
	}
	text, ok := value.(string)
	if !ok || text == "" {
		return "", fmt.Errorf("%w: the subject token's %s claim is not a non-empty string", ErrClaimMissing, name)
	}
	return text, nil
}
