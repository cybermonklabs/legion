package kubernetes_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	workerAccount = "system:serviceaccount:example-ns:example-worker"
	daemonAccount = "system:serviceaccount:example-ns:example-daemon"
	// controllerAccount is an account whose entry gives issue-create to one of its pods,
	// controllerPod (BROKER_EXCHANGE_ISSUE_CREATE_PODS).
	controllerAccount = "system:serviceaccount:example-ns:example-controller"
	// controllerPod is the name of the one pod of controllerAccount whose tokens hold issue-create.
	controllerPod = "example-project-controller"
	// readerAccount is the account the read entry lists, readerService the service its token
	// names and readerSession the session it fixes.
	readerAccount = "system:serviceaccount:example-ns:example-reader"
	readerService = "example-reader"
	readerSession = "example-reader-session"
	project       = "ACME"
	person        = "ada@example.com"
	// fixedSession is the session name the daemon account's entry fixes.
	fixedSession = "legion-daemon:ACME"
	podUID       = "11111111-2222-3333-4444-555555555555"
)

// The principals the listed entries' session names belong to, as the exchange spells them.
const (
	workerPrincipal = "account:" + workerAccount
	daemonPrincipal = "account:" + daemonAccount
	readerPrincipal = "account:" + readerAccount
)

// listed is the provider every decision test asks: one account whose sessions name themselves,
// one account whose session the entry fixes, and one read entry.
func listed(t *testing.T) *kubernetes.Provider {
	t.Helper()
	p, err := kubernetes.New(kubernetes.Config{
		Accounts: []kubernetes.AccountEntry{
			{Account: workerAccount, Project: project, Person: person},
			{Account: daemonAccount, Project: project, Person: person, Session: fixedSession},
		},
		Reads: []kubernetes.ReadEntry{{Account: readerAccount, Service: readerService, Session: readerSession}},
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	return p
}

// build is the provider of accounts and reads composed into a registry, which is where a session
// name two entries fix is refused.
func build(accounts []kubernetes.AccountEntry, reads []kubernetes.ReadEntry) (*identity.Registry, error) {
	p, err := kubernetes.New(kubernetes.Config{Accounts: accounts, Reads: reads})
	if err != nil {
		return nil, err
	}
	return identity.NewRegistry([]identity.Provider{p}, nil)
}

// decide is a pod's trade of token naming session and projects.
func decide(p *kubernetes.Provider, token map[string]any, session string, projects []string) (exchange.Claims, error) {
	return p.Decide(identity.Trade{TokenType: kubernetes.SubjectTokenType, Subject: token, Session: session, Projects: projects})
}

// podToken is a projected service-account token's claims as the exchange is handed them, bound to
// podUID unless uid is empty.
func podToken(account, uid string) map[string]any {
	token := map[string]any{"sub": account}
	if uid != "" {
		token["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
	}
	return token
}

// podTokenNamed is podToken bound to the pod name as well, as a token the kubelet projects carries
// both (kubernetes.io → pod → name and uid).
func podTokenNamed(account, uid, name string) map[string]any {
	return map[string]any{"sub": account, "kubernetes.io": map[string]any{"pod": map[string]any{"uid": uid, "name": name}}}
}

// with is entry with change made to it, for a row that differs from a valid entry in what change
// sets.
func with(entry kubernetes.AccountEntry, change func(*kubernetes.AccountEntry)) kubernetes.AccountEntry {
	change(&entry)
	return entry
}

func TestNewSetRefusesAnEntryItCannotServe(t *testing.T) {
	account := kubernetes.AccountEntry{Account: workerAccount, Project: project, Person: person}
	reader := kubernetes.ReadEntry{Account: readerAccount, Service: readerService, Session: readerSession}
	withReader := func(change func(*kubernetes.ReadEntry)) kubernetes.ReadEntry {
		entry := reader
		change(&entry)
		return entry
	}
	for _, c := range []struct {
		name     string
		accounts []kubernetes.AccountEntry
		reads    []kubernetes.ReadEntry
		names    string
	}{
		{name: "an account that is not a service account subject",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Account = "example-worker" })}, names: "example-worker"},
		{name: "an account with no namespace",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Account = "system:serviceaccount:example-worker" })}, names: "system:serviceaccount:example-worker"},
		{name: "an empty account",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Account = "" })}, names: "account entry 1"},
		{name: "an account with no project",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Project = "  " })}, names: workerAccount},
		{name: "an account with no person",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Person = "" })}, names: workerAccount},
		{name: "an account whose fixed session carries whitespace",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Session = "legion daemon" })}, names: workerAccount},
		{name: "an account whose fixed session is too long",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Session = strings.Repeat("s", exchange.MaxSessionBytes+1) })}, names: workerAccount},
		{name: "an account whose fixed session is a wildcard",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Session = "*" })}, names: workerAccount},
		{name: "the same account twice",
			accounts: []kubernetes.AccountEntry{account, with(account, func(e *kubernetes.AccountEntry) { e.Project = "OTHER" })}, names: "account entry 2"},
		{name: "a session name two accounts fix",
			accounts: []kubernetes.AccountEntry{
				with(account, func(e *kubernetes.AccountEntry) { e.Session = fixedSession }),
				{Account: daemonAccount, Project: project, Person: person, Session: fixedSession},
			}, names: "account entry 1"},
		{name: "a read entry whose account is not a service account subject",
			reads: []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Account = "example-reader" })}, names: `read entry 1, "example-reader"`},
		{name: "a read entry with no account",
			reads: []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Account = "" })}, names: "read entry 1"},
		{name: "a read entry with a blank service",
			reads: []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Service = " " })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry with no service",
			reads: []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Service = "" })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry with no session, which it must fix",
			reads: []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Session = "" })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry whose session carries whitespace",
			reads: []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Session = "example reader" })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry whose session is too long",
			reads: []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Session = strings.Repeat("s", exchange.MaxSessionBytes+1) })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry whose session holds a wildcard",
			reads: []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Session = "example-reader.>" })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "the same read account twice",
			reads: []kubernetes.ReadEntry{reader, withReader(func(e *kubernetes.ReadEntry) { e.Session = "example-reader-other" })}, names: `read entry 2, "` + readerAccount + `"`},
		{name: "an account an account entry and a read entry both list",
			accounts: []kubernetes.AccountEntry{account},
			reads:    []kubernetes.ReadEntry{withReader(func(e *kubernetes.ReadEntry) { e.Account = workerAccount })}, names: `read entry 1, "` + workerAccount + `"`},
		{name: "a session name a read entry and an account fix",
			accounts: []kubernetes.AccountEntry{with(account, func(e *kubernetes.AccountEntry) { e.Session = readerSession })},
			reads:    []kubernetes.ReadEntry{reader}, names: `read entry 1, "` + readerAccount + `"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, err := build(c.accounts, c.reads)
			if err == nil {
				t.Fatalf("NewSet(%s) = %v, want a refusal", c.name, set)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("NewSet(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

// TestNewRefusesInvalidIssueCreateEntries holds no row for an entry that names a project and no
// person: TestNewSetRefusesAnEntryItCannotServe refuses that entry whether or not it is marked.
func TestNewRefusesInvalidIssueCreateEntries(t *testing.T) {
	controller := kubernetes.AccountEntry{Account: controllerAccount, Project: project, Person: person, IssueCreatePod: controllerPod}
	for _, tc := range []struct {
		name  string
		entry kubernetes.AccountEntry
	}{
		{name: "namespace default account",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.Account = "system:serviceaccount:example-ns:default" })},
		{name: "shared public-session entry with no project",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.Project = "" })},
		{name: "personless entry with no project and no person",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.Project, e.Person = "", "" })},
		{name: "job entry",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.Project, e.Person, e.Job = "", "", jobList(t, project) })},
		{name: "fixed session",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.Session = "fixed-controller" })},
		{name: "daemon fixed session",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.Session = fixedSession })},
		{name: "pod name that is no DNS name",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.IssueCreatePod = "Example_Controller" })},
		{name: "pod name with two dots together",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.IssueCreatePod = "a..b" })},
		{name: "pod name with a label that begins with -",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.IssueCreatePod = "a.-b" })},
		{name: "pod name with a label that ends with -",
			entry: with(controller, func(e *kubernetes.AccountEntry) { e.IssueCreatePod = "a-.b" })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := kubernetes.New(kubernetes.Config{Accounts: []kubernetes.AccountEntry{tc.entry}})
			if err == nil {
				t.Fatalf("kubernetes.New(%s) = %v, want refusal", tc.name, p)
			}
			if !strings.Contains(err.Error(), tc.entry.Account) {
				t.Errorf("kubernetes.New(%s) refused with %q, which does not name %q", tc.name, err, tc.entry.Account)
			}
		})
	}
	// The control: a dotted pod name, dot-joined DNS labels, is taken.
	if _, err := kubernetes.New(kubernetes.Config{Accounts: []kubernetes.AccountEntry{
		with(controller, func(e *kubernetes.AccountEntry) { e.IssueCreatePod = "example.a-controller" })}}); err != nil {
		t.Errorf("kubernetes.New with the dotted pod name example.a-controller = %v, want it taken", err)
	}
}

// TestAnAccountEntryWithNoProjectNamesNone: an account entry may name a person and no project,
// which is the shared public-session account's entry. Its pods' tokens are named, act for the
// entry's person, and name no project; a request naming one is refused as any entry's is; and
// MappedProjects answers the same empty list. A blank project that is not empty is still refused.
func TestAnAccountEntryWithNoProjectNamesNone(t *testing.T) {
	p, err := kubernetes.New(kubernetes.Config{Accounts: []kubernetes.AccountEntry{{Account: workerAccount, Person: person}}})
	if err != nil {
		t.Fatalf("NewSet with an account entry naming no project = %v, want it taken", err)
	}
	claims, err := decide(p, podToken(workerAccount, podUID), "public-session-1", nil)
	want := exchange.Claims{Session: "public-session-1", Person: person, Scope: exchange.ProjectScopeNamed, Principal: workerPrincipal, Instance: podUID}
	if err != nil || !reflect.DeepEqual(claims, want) {
		t.Fatalf("decide(a pod's trade under an entry naming no project) = %+v, %v; want %+v: named, its person, no project", claims, err, want)
	}
	if _, err := decide(p, podToken(workerAccount, podUID), "public-session-1", []string{project}); !errors.Is(err, exchange.ErrProjectsFixed) {
		t.Fatalf("a request naming %s under an entry naming none = %v, want ErrProjectsFixed", project, err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{p}, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	if gotPerson, projects, ok := registry.Policy().MappedProjects(workerPrincipal); gotPerson != person || len(projects) != 0 || !ok {
		t.Fatalf("MappedProjects = %q, %v, %v; want %s, no project, true", gotPerson, projects, ok, person)
	}
	if _, err := kubernetes.New(kubernetes.Config{Accounts: []kubernetes.AccountEntry{{Account: workerAccount, Project: "  ", Person: person}}}); err == nil {
		t.Fatal("NewSet with an account entry whose project is blank but not empty = nil error, want a refusal")
	}
}

// TestTheReservationsAreTheNamesTheEntriesFix: every session name an entry fixes is reserved for
// that entry's principal, in the order the entries were listed, and a name no entry fixes is not
// reserved at all.
func TestTheReservationsAreTheNamesTheEntriesFix(t *testing.T) {
	registry, err := identity.NewRegistry([]identity.Provider{listed(t)}, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	want := []exchange.Reservation{
		{Session: fixedSession, Principal: daemonPrincipal},
		{Session: readerSession, Principal: readerPrincipal},
	}
	if got := registry.Policy().Reservations(); !slices.Equal(got, want) {
		t.Fatalf("Reservations = %+v, want %+v", got, want)
	}
}

// TestPodAnswersTheListedAccount pins what each kind of entry answers, Instance included: an
// entry that fixes no session answers the pod uid, which a registration has to name for the
// exchange to go through, and an entry that fixes one answers none, since every pod of that
// account writes under the configuration's name and is registered for nothing. A read entry
// always fixes one, and answers its service and session, the project scope that writes nothing,
// and no person and no project. The daemon account's entry fixes legion-daemon:ACME, the daemon
// session of its own project, so it answers LegionStatus too
// (TestPodGivesLegionStatusToTheDaemonsEntryAlone).
func TestPodAnswersTheListedAccount(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    exchange.Claims
	}{
		{name: "the session the request names", token: podToken(workerAccount, podUID), session: "implementer-g1",
			want: exchange.Claims{Session: "implementer-g1", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, Instance: podUID}},
		{name: "the session the entry fixes, the request naming none", token: podToken(daemonAccount, podUID), session: "",
			want: exchange.Claims{Session: fixedSession, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, LegionStatus: true, Principal: daemonPrincipal}},
		{name: "the session the entry fixes, the request naming the same", token: podToken(daemonAccount, podUID), session: fixedSession,
			want: exchange.Claims{Session: fixedSession, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, LegionStatus: true, Principal: daemonPrincipal}},
		{name: "another pod of the account is the same principal", token: podToken(daemonAccount, "another-pod-uid"), session: "",
			want: exchange.Claims{Session: fixedSession, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, LegionStatus: true, Principal: daemonPrincipal}},
		{name: "a read entry's session, the request naming none", token: podToken(readerAccount, podUID), session: "",
			want: exchange.Claims{Session: readerSession, Service: readerService, Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
		{name: "a read entry's session, the request naming the same", token: podToken(readerAccount, podUID), session: readerSession,
			want: exchange.Claims{Session: readerSession, Service: readerService, Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
		{name: "another pod of the read account is the same principal", token: podToken(readerAccount, "another-pod-uid"), session: "",
			want: exchange.Claims{Session: readerSession, Service: readerService, Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(set, c.token, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("decide(a pod's trade, %s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

// TestPodGivesIssueCreateToTheNamedPodAlone: an entry that names its controller pod gives
// issue-create to a token of its account bound to a pod of that name, across the controller's
// dynamic sessions, and to no other pod of the account: a pod of another name, a pod whose token
// carries no name, and a pod of another account with the same name hold none. The name is read
// from the token's signed claims (kubernetes.io → pod → name), which the Kubernetes API server
// binds to the pod's UID and account when it mints the token.
func TestPodGivesIssueCreateToTheNamedPodAlone(t *testing.T) {
	controllerPrincipal := kubernetes.Principal(controllerAccount)
	p, err := kubernetes.New(kubernetes.Config{
		Accounts: []kubernetes.AccountEntry{
			{Account: controllerAccount, Project: project, Person: person, IssueCreatePod: controllerPod},
			{Account: workerAccount, Project: project, Person: person},
		},
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}

	for _, step := range []struct {
		name, uid, session string
	}{
		{"initial controller session", "pod-uid-ctrl-1", "ses_ctrl_initial"},
		{"resumed controller session on replacement pod", "pod-uid-ctrl-2", "ses_ctrl_initial"},
		{"fresh replacement session on new pod", "pod-uid-ctrl-3", "ses_ctrl_replacement"},
	} {
		t.Run(step.name, func(t *testing.T) {
			if err := p.Registration(controllerAccount, step.uid, step.session); err != nil {
				t.Fatalf("Registration(%s): %v", step.name, err)
			}
			got, err := decide(p, podTokenNamed(controllerAccount, step.uid, controllerPod), step.session, nil)
			want := exchange.Claims{
				Session:     step.session,
				Person:      person,
				Scope:       exchange.ProjectScopeNamed,
				Projects:    []string{project},
				IssueCreate: true,
				Principal:   controllerPrincipal,
				Instance:    step.uid,
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("decide(%s) = %+v, %v; want %+v", step.name, got, err, want)
			}
		})
	}

	for _, c := range []struct {
		name  string
		token map[string]any
	}{
		{"a pod of the account with another name", podTokenNamed(controllerAccount, podUID, "example-project-issue-7")},
		{"a pod of the account whose name ends in the controller's", podTokenNamed(controllerAccount, podUID, "x-"+controllerPod)},
		{"a pod of the account whose token carries no name", podToken(controllerAccount, podUID)},
		{"a pod of another account with the controller's name", podTokenNamed(workerAccount, podUID, controllerPod)},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := decide(p, c.token, "ses_other_1", nil)
			if err != nil {
				t.Fatalf("decide(%s): %v", c.name, err)
			}
			if got.IssueCreate {
				t.Errorf("decide(%s).IssueCreate = true, want false", c.name)
			}
		})
	}

	if _, err := decide(p, podTokenNamed(controllerAccount, podUID, controllerPod), "", nil); !errors.Is(err, exchange.ErrSessionRequired) {
		t.Errorf("decide with empty session = %v, want ErrSessionRequired", err)
	}
	if _, err := decide(p, podTokenNamed(controllerAccount, podUID, controllerPod), fixedSession, nil); !errors.Is(err, exchange.ErrSessionInvalid) {
		t.Errorf("decide with daemon session = %v, want ErrSessionInvalid", err)
	}
	if err := p.Registration(controllerAccount, podUID, fixedSession); !errors.Is(err, exchange.ErrSessionInvalid) {
		t.Errorf("Registration with daemon session = %v, want ErrSessionInvalid", err)
	}
}

func TestPodRefusesWhatItCannotDecide(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    error
		names   string
	}{
		{name: "a token with no subject", token: map[string]any{}, session: "implementer-g1", want: exchange.ErrClaimMissing, names: "sub"},
		{name: "a subject that is not a string", token: map[string]any{"sub": 7}, session: "implementer-g1", want: exchange.ErrClaimMissing, names: "sub"},
		{name: "a token bound to no pod", token: podToken(workerAccount, ""), session: "implementer-g1", want: exchange.ErrNoPodBinding, names: workerAccount},
		{name: "a pod binding with no uid", token: map[string]any{"sub": workerAccount, "kubernetes.io": map[string]any{"pod": map[string]any{}}},
			session: "implementer-g1", want: exchange.ErrNoPodBinding, names: workerAccount},
		{name: "an account no entry lists", token: podToken("system:serviceaccount:example-ns:example-other", podUID),
			session: "implementer-g1", want: exchange.ErrNoEntry, names: "system:serviceaccount:example-ns:example-other"},
		{name: "a session the entry does not fix", token: podToken(daemonAccount, podUID), session: "implementer-g1",
			want: exchange.ErrSessionMismatch, names: fixedSession},
		{name: "a session the read entry does not fix", token: podToken(readerAccount, podUID), session: "implementer-g1",
			want: exchange.ErrSessionMismatch, names: readerSession},
		{name: "a read account's token bound to no pod", token: podToken(readerAccount, ""), session: "",
			want: exchange.ErrNoPodBinding, names: readerAccount},
		{name: "no session where the entry fixes none", token: podToken(workerAccount, podUID), session: "",
			want: exchange.ErrSessionRequired, names: workerAccount},
		{name: "a session carrying whitespace", token: podToken(workerAccount, podUID), session: "implementer g1",
			want: exchange.ErrSessionInvalid, names: workerAccount},
		{name: "a session longer than the cap", token: podToken(workerAccount, podUID), session: strings.Repeat("s", exchange.MaxSessionBytes+1),
			want: exchange.ErrSessionInvalid, names: workerAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(set, c.token, c.session, nil)
			if !errors.Is(err, c.want) {
				t.Fatalf("decide(a pod's trade, %s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("decide(a pod's trade, %s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

// TestRegistrationRefusesWhatNeedsNoRegistration pins what a pod-session registration may be
// written for: the pod of an entry that fixes no session, and nothing else. A token bound to no
// pod proves only that the account exists, an account no entry lists exchanges nothing to begin
// with, and an entry that fixes a session writes under the configuration's name, so registering
// one of its pods would say something no exchange reads. A read entry always fixes its session,
// so its account is refused as such an entry is, 409 SESSION_FIXED at the route, never as an
// account no entry lists.
func TestRegistrationRefusesWhatNeedsNoRegistration(t *testing.T) {
	set := listed(t)
	if err := set.Registration(workerAccount, podUID, "implementer-g1"); err != nil {
		t.Fatalf("Registration of a pod of %s for a name of its own = %v, want it accepted", workerAccount, err)
	}
	for _, c := range []struct {
		name         string
		account, uid string
		session      string
		want         error
		names        string
	}{
		{name: "a token bound to no pod", account: workerAccount, uid: "", session: "implementer-g1",
			want: exchange.ErrNoPodBinding, names: workerAccount},
		{name: "an account no entry lists", account: "system:serviceaccount:example-ns:example-other", uid: podUID,
			session: "implementer-g1", want: exchange.ErrNoEntry, names: "system:serviceaccount:example-ns:example-other"},
		{name: "an entry that fixes a session", account: daemonAccount, uid: podUID, session: fixedSession,
			want: exchange.ErrSessionFixed, names: fixedSession},
		{name: "a read entry, which fixes its session", account: readerAccount, uid: podUID, session: readerSession,
			want: exchange.ErrSessionFixed, names: readerSession},
		{name: "a read entry asked for another name", account: readerAccount, uid: podUID, session: "implementer-g1",
			want: exchange.ErrSessionFixed, names: readerAccount},
		{name: "a session carrying whitespace", account: workerAccount, uid: podUID, session: "implementer g1",
			want: exchange.ErrSessionInvalid, names: workerAccount},
		{name: "a session holding U+202E, a format character that writes nothing visible", account: workerAccount, uid: podUID, session: "implementer\u202eg1",
			want: exchange.ErrSessionInvalid, names: workerAccount},
		{name: "no session at all", account: workerAccount, uid: podUID, session: "",
			want: exchange.ErrSessionInvalid, names: workerAccount},
		// A Legion daemon's session is only its own entry's fixed one (exchange.DaemonNamed), so a
		// pod of an entry that fixes none is never registered for it, its own project's or another's.
		{name: "the session of its project's Legion daemon", account: workerAccount, uid: podUID, session: fixedSession,
			want: exchange.ErrSessionInvalid, names: exchange.DaemonSessionRule},
		{name: "the session of another project's Legion daemon", account: workerAccount, uid: podUID, session: "legion-daemon:OTHER",
			want: exchange.ErrSessionInvalid, names: exchange.DaemonSessionRule},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := set.Registration(c.account, c.uid, c.session)
			if !errors.Is(err, c.want) {
				t.Fatalf("Registration(%s) = %v; want %v", c.name, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("Registration(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

// TestIssuerNamedHoldsARecordedIssuerToTheEntry: IssuerNamed reads the issuer URL a registration
// recorded as that issuer's name now and holds it to the account's entry by the rule a pod's own
// trade is held to, so the trade of a token of that URL is refused exactly where IssuerNamed
// refuses it. A renamed issuer keeps what it proved, a name moved to another URL takes nothing the
// URL before it proved, and a URL the broker no longer trusts is refused.
func TestIssuerNamedHoldsARecordedIssuerToTheEntry(t *testing.T) {
	first := oidc.NamedIssuer{Name: "first", URL: "https://oidc.first.example"}
	second := oidc.NamedIssuer{Name: "second", URL: "https://oidc.second.example"}
	for _, c := range []struct {
		name         string
		issuers      []oidc.NamedIssuer
		entry        []string
		account, url string
		want         error
	}{
		{"an issuer the entry names", []oidc.NamedIssuer{first, second}, []string{"first"}, workerAccount, first.URL, nil},
		{"an issuer the entry does not name", []oidc.NamedIssuer{first, second}, []string{"first"}, workerAccount, second.URL, exchange.ErrIssuerNotNamed},
		{"an issuer the broker no longer trusts", []oidc.NamedIssuer{first, second}, []string{"first", "second"}, workerAccount, "https://oidc.retired.example", exchange.ErrIssuerNotNamed},
		{"an account no entry lists", []oidc.NamedIssuer{first, second}, []string{"first"}, daemonAccount, first.URL, exchange.ErrNoEntry},
		{"the one issuer of a bare URL", []oidc.NamedIssuer{{URL: first.URL}}, nil, workerAccount, first.URL, nil},
		{"a renamed issuer", []oidc.NamedIssuer{{Name: "home", URL: first.URL}, second}, []string{"home"}, workerAccount, first.URL, nil},
		{"a name moved to another URL", []oidc.NamedIssuer{{Name: "first", URL: second.URL}, {Name: "second", URL: first.URL}}, []string{"first"}, workerAccount, first.URL, exchange.ErrIssuerNotNamed},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := kubernetes.New(kubernetes.Config{
				Issuers: c.issuers, ExchangeIssuers: c.issuers,
				Accounts: []kubernetes.AccountEntry{{Account: workerAccount, Project: project, Person: person, Issuers: c.entry}},
			})
			if err != nil {
				t.Fatalf("kubernetes.New: %v", err)
			}
			if err := p.IssuerNamed(c.account, c.url); !errors.Is(err, c.want) {
				t.Fatalf("IssuerNamed(%s, %s) = %v, want %v", c.account, c.url, err, c.want)
			}
			if c.account != workerAccount {
				return
			}
			token := podToken(workerAccount, podUID)
			token["iss"] = c.url
			if _, err := decide(p, token, "implementer-g1", nil); (err == nil) != (c.want == nil) {
				t.Errorf("the pod's own trade of a token of %s = %v, where IssuerNamed answered %v", c.url, err, c.want)
			}
		})
	}
}

func TestPodNeverRepeatsAnUnusableSessionName(t *testing.T) {
	set := listed(t)
	const unusable = "implementer\x00g1"
	_, err := decide(set, podToken(workerAccount, podUID), unusable, nil)
	if !errors.Is(err, exchange.ErrSessionInvalid) {
		t.Fatalf("decide(a pod's trade, an unprintable session) = %v, want ErrSessionInvalid", err)
	}
	if strings.Contains(err.Error(), unusable) {
		t.Errorf("decide(a pod's trade) refused with %q, which repeats what the request sent", err)
	}
}

func TestSessionAtTheCapIsUsable(t *testing.T) {
	set := listed(t)
	name := strings.Repeat("s", exchange.MaxSessionBytes)
	claims, err := decide(set, podToken(workerAccount, podUID), name, nil)
	if err != nil || claims.Session != name {
		t.Fatalf("decide(a pod's trade, a session of exactly %d bytes) = %+v, %v; want it answered", exchange.MaxSessionBytes, claims, err)
	}
}
