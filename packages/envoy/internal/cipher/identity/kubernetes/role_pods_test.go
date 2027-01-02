package kubernetes_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	roleGroupForm    = "access-broker-{role}@example.com"
	workerPrincipalE = "wp-example-worker@example-project.iam.gserviceaccount.com"
	readerPrincipalE = "wp-example-reader@example-project.iam.gserviceaccount.com"
	jobPrincipalE    = "example-job@example-project.iam.gserviceaccount.com"
)

type subject struct {
	roles      []string
	principal  string
	noRoles    bool
	repeated   bool
	malformed  bool
	noReading  bool
	badAddress bool
}

func (s subject) context(t *testing.T) context.Context {
	t.Helper()
	if s.noReading {
		return context.Background()
	}
	front, err := rolefront.Enforce(roleGroupForm, "wp-")
	if err != nil {
		t.Fatalf("rolefront.Enforce: %v", err)
	}
	h := http.Header{}
	groups := make([]string, 0, len(s.roles))
	for _, role := range s.roles {
		groups = append(groups, strings.ReplaceAll(roleGroupForm, "{role}", role))
	}
	switch {
	case s.noRoles:
	case s.malformed:
		h.Add(rolefront.SubjectRolesHeader, strings.Join(groups, ", "))
	case s.repeated:
		h.Add(rolefront.SubjectRolesHeader, strings.Join(groups, ","))
		h.Add(rolefront.SubjectRolesHeader, strings.Join(groups, ","))
	default:
		h.Add(rolefront.SubjectRolesHeader, strings.Join(groups, ","))
	}
	switch {
	case s.badAddress:
		h.Add(rolefront.SubjectPrincipalHeader, "not an address")
	case s.principal != "":
		h.Add(rolefront.SubjectPrincipalHeader, s.principal)
	}
	return identity.WithFrontRoles(context.Background(), identity.ReadFrontRoles(front, h, rolefront.SubjectRolesHeader, rolefront.SubjectPrincipalHeader))
}

func rolesDecide(t *testing.T, change func(*kubernetes.Config)) *kubernetes.Provider {
	t.Helper()
	config := kubernetes.Config{
		RolesDecide: true,
		Accounts: []kubernetes.AccountEntry{
			{Account: workerAccount, Project: "OTHER", Person: "grace@example.com", Session: "example-fixed"},
			{Account: daemonAccount, Project: project, Person: person, Session: fixedSession},
		},
		Reads: []kubernetes.ReadEntry{{Account: readerAccount, Service: readerService, Session: readerSession}},
	}
	if change != nil {
		change(&config)
	}
	p, err := kubernetes.New(config)
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	return p
}

func decideAs(t *testing.T, p *kubernetes.Provider, who subject, token map[string]any, session string, projects []string) (exchange.Claims, error) {
	t.Helper()
	return p.Decide(identity.Trade{TokenType: kubernetes.SubjectTokenType, Subject: token, Session: session, Projects: projects, Context: who.context(t)})
}

func TestUnderAnEnforcingFrontThePodsRolesDecideItsTrade(t *testing.T) {
	t.Parallel()
	p := rolesDecide(t, nil)
	for _, c := range []struct {
		name     string
		who      subject
		account  string
		session  string
		projects []string
		want     exchange.Claims
	}{
		{name: "read-only reads as its one service under the session its principal gives",
			who: subject{roles: []string{"read-only", "service-example-reader"}, principal: readerPrincipalE}, account: readerAccount,
			want: exchange.Claims{Session: "example-reader", Service: "example-reader", Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
		{name: "read-only naming its own session",
			who: subject{roles: []string{"read-only", "service-example-reader"}, principal: readerPrincipalE}, account: readerAccount, session: "example-reader",
			want: exchange.Claims{Session: "example-reader", Service: "example-reader", Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
		{name: "read-only beside issue-create creates no issue",
			who: subject{roles: []string{"read-only", "service-example-reader", "issue-create"}, principal: readerPrincipalE}, account: readerAccount,
			want: exchange.Claims{Session: "example-reader", Service: "example-reader", Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
		{name: "jobs-<project> writes in that project as the account, under the whole local part of a principal with no wp-",
			who: subject{roles: []string{"jobs-acme"}, principal: jobPrincipalE}, account: jobAccount,
			want: exchange.Claims{Session: "example-job", Service: jobAccount, Job: true, Scope: jobList(t, project).Scope(), Projects: []string{project}, Principal: "account:" + jobAccount}},
		{name: "jobs-public writes in the public projects",
			who: subject{roles: []string{"jobs-public"}, principal: jobPrincipalE}, account: jobAccount,
			want: exchange.Claims{Session: "example-job", Service: jobAccount, Job: true, Scope: jobList(t, oauthwire.ProjectScopePublic).Scope(), Principal: "account:" + jobAccount}},
		{name: "jobs-<project> beside issue-create creates no issue, since a job acts for no person",
			who: subject{roles: []string{"jobs-acme", "issue-create"}, principal: jobPrincipalE}, account: jobAccount,
			want: exchange.Claims{Session: "example-job", Service: jobAccount, Job: true, Scope: jobList(t, project).Scope(), Projects: []string{project}, Principal: "account:" + jobAccount}},
		{name: "a daemon beside issue-create creates no issue, since its session is fixed",
			who: subject{roles: []string{"exchange-acme", "pod-register", "service-legion-daemon", "issue-create"}, principal: workerPrincipalE}, account: workerAccount,
			want: exchange.Claims{Session: fixedSession, Service: workerAccount, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, OwnerOf: project, LegionStatus: true}},
		{name: "exchange-<project> beside pod-register is the project's daemon, whatever the entry fixes",
			who: subject{roles: []string{"exchange-acme", "pod-register", "service-legion-daemon"}, principal: workerPrincipalE}, account: workerAccount,
			want: exchange.Claims{Session: fixedSession, Service: workerAccount, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, OwnerOf: project, LegionStatus: true}},
		{name: "exchange-<project> alone trades under the session it names, held to its pod",
			who: subject{roles: []string{"exchange-acme"}, principal: workerPrincipalE}, account: workerAccount, session: "implementer-g1",
			want: exchange.Claims{Session: "implementer-g1", Service: workerAccount, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, OwnerOf: project, Instance: podUID}},
		{name: "exchange-<project> beside issue-create creates issues",
			who: subject{roles: []string{"exchange-acme", "issue-create"}, principal: workerPrincipalE}, account: workerAccount, session: "implementer-g1",
			want: exchange.Claims{Session: "implementer-g1", Service: workerAccount, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, OwnerOf: project, Instance: podUID, IssueCreate: true}},
		{name: "an account no entry lists",
			who: subject{roles: []string{"exchange-acme"}, principal: workerPrincipalE}, account: "system:serviceaccount:example-ns:unlisted", session: "implementer-g1",
			want: exchange.Claims{Session: "implementer-g1", Service: "system:serviceaccount:example-ns:unlisted", Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: "account:system:serviceaccount:example-ns:unlisted", OwnerOf: project, Instance: podUID}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := decideAs(t, p, c.who, podToken(c.account, podUID), c.session, c.projects)
			if err != nil {
				t.Fatalf("Decide = %v, want %+v", err, c.want)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Decide = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestUnderAnEnforcingFrontAPodTheRolesDoNotAdmitIsRefused(t *testing.T) {
	t.Parallel()
	issuers := []oidc.NamedIssuer{{Name: "boxes", URL: boxesIssuer}, {Name: "central", URL: centralIssuer}}
	p := rolesDecide(t, func(c *kubernetes.Config) { c.Issuers, c.ExchangeIssuers = issuers, issuers })
	token := func(account string) map[string]any { return issuedPodToken(centralIssuer, account, podUID) }
	for _, c := range []struct {
		name     string
		who      subject
		token    map[string]any
		session  string
		projects []string
		want     []error
	}{
		{name: "a request that carries no reading of the headers", who: subject{noReading: true}, token: token(daemonAccount),
			want: []error{identity.ErrRoleRefused, identity.ErrNoFrontReading}},
		{name: "a listed daemon with no roles header", who: subject{noRoles: true, principal: workerPrincipalE}, token: token(daemonAccount),
			want: []error{identity.ErrRoleRefused, rolefront.ErrMissing}},
		{name: "the roles header twice", who: subject{roles: []string{"exchange-acme"}, repeated: true, principal: workerPrincipalE}, token: token(workerAccount),
			want: []error{identity.ErrRoleRefused, rolefront.ErrRepeated}},
		{name: "a roles entry that is no address", who: subject{roles: []string{"exchange-acme", "read-only"}, malformed: true, principal: workerPrincipalE}, token: token(workerAccount),
			want: []error{identity.ErrRoleRefused, rolefront.ErrMalformed}},
		{name: "roles of no scope kind", who: subject{roles: []string{"service-example-reader", "issue-create"}, principal: readerPrincipalE}, token: token(readerAccount),
			want: []error{identity.ErrRoleRefused}},
		{name: "roles of two scope kinds", who: subject{roles: []string{"read-only", "jobs-acme", "service-example-reader"}, principal: readerPrincipalE}, token: token(readerAccount),
			want: []error{identity.ErrRoleRefused}},
		{name: "two exchange roles", who: subject{roles: []string{"exchange-acme", "exchange-other"}, principal: workerPrincipalE}, token: token(workerAccount), session: "implementer-g1",
			want: []error{identity.ErrRoleRefused}},
		{name: "read-only with no service role", who: subject{roles: []string{"read-only"}, principal: readerPrincipalE}, token: token(readerAccount),
			want: []error{identity.ErrRoleRefused, identity.ErrNoServiceRole}},
		{name: "read-only with two service roles", who: subject{roles: []string{"read-only", "service-a", "service-b"}, principal: readerPrincipalE}, token: token(readerAccount),
			want: []error{identity.ErrRoleRefused, identity.ErrNoServiceRole}},
		{name: "a job with no principal header", who: subject{roles: []string{"jobs-acme"}}, token: token(jobAccount),
			want: []error{identity.ErrRoleRefused, rolefront.ErrMissing}},
		{name: "a job whose principal is no address", who: subject{roles: []string{"jobs-acme"}, badAddress: true}, token: token(jobAccount),
			want: []error{identity.ErrRoleRefused, rolefront.ErrMalformed}},
		{name: "a job naming a session other than its principal's", who: subject{roles: []string{"jobs-acme"}, principal: jobPrincipalE}, token: token(jobAccount), session: "another",
			want: []error{exchange.ErrSessionMismatch}},
		{name: "a worker naming a daemon's session", who: subject{roles: []string{"exchange-acme"}, principal: workerPrincipalE}, token: token(workerAccount), session: fixedSession,
			want: []error{exchange.ErrSessionInvalid}},
		{name: "a daemon naming another session", who: subject{roles: []string{"exchange-acme", "pod-register"}, principal: workerPrincipalE}, token: token(daemonAccount), session: "implementer-g1",
			want: []error{exchange.ErrSessionMismatch}},
		{name: "read-only naming a project", who: subject{roles: []string{"read-only", "service-example-reader"}, principal: readerPrincipalE}, token: token(readerAccount), projects: []string{project},
			want: []error{exchange.ErrProjectsNoPerson}},
		{name: "an exchange pod naming another project", who: subject{roles: []string{"exchange-acme"}, principal: workerPrincipalE}, token: token(workerAccount), session: "implementer-g1", projects: []string{"OTHER"},
			want: []error{exchange.ErrProjectsFixed}},
		{name: "a token bound to no pod", who: subject{roles: []string{"exchange-acme"}, principal: workerPrincipalE}, token: issuedPodToken(centralIssuer, workerAccount, ""),
			want: []error{exchange.ErrNoPodBinding}},
		{name: "a token of an issuer the exchange does not take", who: subject{roles: []string{"exchange-acme"}, principal: workerPrincipalE}, token: issuedPodToken("https://elsewhere.example/id", workerAccount, podUID), session: "implementer-g1",
			want: []error{exchange.ErrIssuerNotNamed}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := decideAs(t, p, c.who, c.token, c.session, c.projects)
			if err == nil {
				t.Fatalf("Decide = %+v, want a refusal", got)
			}
			for _, want := range c.want {
				if !errors.Is(err, want) {
					t.Fatalf("Decide = %v, want it to be %v", err, want)
				}
			}
		})
	}
}

func TestUnderAnEnforcingFrontAPersonsPodNeedsNoRoleAndCarriesTheRolesHeader(t *testing.T) {
	t.Parallel()
	persons := adasPods()
	issuers := []oidc.NamedIssuer{{Name: "boxes", URL: boxesIssuer}, {Name: "central", URL: centralIssuer}}
	p, err := kubernetes.New(kubernetes.Config{RolesDecide: true, Issuers: issuers, ExchangeIssuers: issuers, PersonPods: persons})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	trade := identity.Trade{TokenType: kubernetes.SubjectTokenType, Subject: issuedPodToken(centralIssuer, sessionAccount, podUID), Session: agentSessionID, Token: adaPodToken,
		Context: subject{}.context(t)}
	got, err := p.Decide(trade)
	if err != nil || got.Person != person || !got.PersonPod {
		t.Fatalf("Decide(a person's pod, an empty roles header) = %+v, %v; want the roster's person", got, err)
	}
	trade.Context = subject{noRoles: true}.context(t)
	if got, err := p.Decide(trade); !errors.Is(err, identity.ErrRoleRefused) || !errors.Is(err, rolefront.ErrMissing) {
		t.Fatalf("Decide(a person's pod, no roles header) = %+v, %v; want the missing header refused: the front sets an empty one", got, err)
	}
	trade.Context = subject{roles: []string{"service-agent-session"}}.context(t)
	if got, err := p.Decide(trade); err != nil || got.Person != person {
		t.Fatalf("Decide(a person's pod, roles of no scope kind) = %+v, %v; want the roster's person", got, err)
	}
	trade.Context = subject{roles: []string{"exchange-acme"}, repeated: true}.context(t)
	if got, err := p.Decide(trade); !errors.Is(err, rolefront.ErrRepeated) {
		t.Fatalf("Decide(a person's pod, the roles header twice) = %+v, %v; want the header refused", got, err)
	}
	trade.Subject = issuedPodToken(centralIssuer, "system:serviceaccount:engineering:not-rostered", podUID)
	trade.Context = subject{noRoles: true}.context(t)
	if got, err := p.Decide(trade); !errors.Is(err, identity.ErrRoleRefused) || !errors.Is(err, rolefront.ErrMissing) {
		t.Fatalf("Decide(an account the roster does not hold, no roles header) = %+v, %v; want the missing header refused", got, err)
	}
}

func TestWithTheRoleFrontOffTheListDecidesAndNoHeaderIsRead(t *testing.T) {
	t.Parallel()
	p := listed(t)
	who := subject{roles: []string{"read-only", "service-example-reader"}, principal: readerPrincipalE}
	got, err := decideAs(t, p, who, podToken(workerAccount, podUID), "implementer-g1", nil)
	want := exchange.Claims{Session: "implementer-g1", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, Instance: podUID}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Decide(a listed worker whose context carries read-only roles) = %+v, %v; want %+v, its entry's answer", got, err, want)
	}
	if got, err := decideAs(t, p, subject{roles: []string{"exchange-acme"}, principal: workerPrincipalE}, podToken("system:serviceaccount:example-ns:unlisted", podUID), "implementer-g1", nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Fatalf("Decide(an unlisted account whose context carries exchange roles) = %+v, %v; want %v", got, err, exchange.ErrNoEntry)
	}
}

func TestUnderAnEnforcingFrontRegistrationAndIssuerNamedReadNoEntry(t *testing.T) {
	t.Parallel()
	issuers := []oidc.NamedIssuer{{Name: "boxes", URL: boxesIssuer}, {Name: "central", URL: centralIssuer}}
	p := rolesDecide(t, func(c *kubernetes.Config) {
		c.Issuers, c.ExchangeIssuers = issuers, issuers[1:]
		c.RegistrarsDecide = true
		c.Accounts = append(c.Accounts, kubernetes.AccountEntry{Account: controllerAccount, Project: project, Person: person, Issuers: []string{"boxes"}})
	})
	unlisted := "system:serviceaccount:example-ns:unlisted"
	if err := p.Registration(unlisted, podUID, "implementer-g1"); err != nil {
		t.Errorf("Registration(an account no entry lists) = %v, want none", err)
	}
	if err := p.Registration(daemonAccount, podUID, "implementer-g1"); err != nil {
		t.Errorf("Registration(an account whose entry fixes a session) = %v, want none: the roles, at the route, say whether a session is fixed", err)
	}
	if err := p.Registration(unlisted, "", "implementer-g1"); !errors.Is(err, exchange.ErrNoPodBinding) {
		t.Errorf("Registration(a token bound to no pod) = %v, want %v", err, exchange.ErrNoPodBinding)
	}
	if err := p.Registration(unlisted, podUID, fixedSession); !errors.Is(err, exchange.ErrSessionInvalid) {
		t.Errorf("Registration(a daemon's session) = %v, want %v", err, exchange.ErrSessionInvalid)
	}
	if err := p.IssuerNamed(unlisted, centralIssuer); err != nil {
		t.Errorf("IssuerNamed(an account no entry lists, an issuer the exchange takes) = %v, want none", err)
	}
	if err := p.IssuerNamed(controllerAccount, centralIssuer); err != nil {
		t.Errorf("IssuerNamed(an account whose entry names another issuer, an issuer the exchange takes) = %v, want none", err)
	}
	if err := p.IssuerNamed(unlisted, boxesIssuer); !errors.Is(err, exchange.ErrIssuerNotNamed) {
		t.Errorf("IssuerNamed(an issuer BROKER_K8S_OIDC_ISSUER holds that the exchange does not take) = %v, want %v", err, exchange.ErrIssuerNotNamed)
	}
	if err := p.IssuerNamed(unlisted, "https://elsewhere.example/id"); !errors.Is(err, exchange.ErrIssuerNotNamed) {
		t.Errorf("IssuerNamed(an issuer no setting holds) = %v, want %v", err, exchange.ErrIssuerNotNamed)
	}
}

func TestWithTheRegistrarsFamilyLeftOutRegistrationReadsItsEntry(t *testing.T) {
	t.Parallel()
	p := rolesDecide(t, nil)
	if err := p.Registration(daemonAccount, podUID, "implementer-g1"); !errors.Is(err, exchange.ErrSessionFixed) {
		t.Errorf("Registration(an account whose entry fixes a session), the exchange family on and the registrars family left out = %v, want %v: the entry decides", err, exchange.ErrSessionFixed)
	}
	if err := p.Registration(readerAccount, podUID, "implementer-g1"); !errors.Is(err, exchange.ErrSessionFixed) {
		t.Errorf("Registration(a read entry's account) = %v, want %v", err, exchange.ErrSessionFixed)
	}
	if err := p.Registration("system:serviceaccount:example-ns:unlisted", podUID, "implementer-g1"); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Registration(an account no entry lists) = %v, want %v", err, exchange.ErrNoEntry)
	}
}
