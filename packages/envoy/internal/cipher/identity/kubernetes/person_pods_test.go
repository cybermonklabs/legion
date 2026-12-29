package kubernetes_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

const (
	centralIssuer    = "https://central.example/id/CLUSTER"
	boxesIssuer      = "https://boxes.example/id/CLUSTER"
	exchangeAudience = "example-exchange"
	sessionAccount   = "system:serviceaccount:engineering:agent-session"
	adaPodToken      = "ada-pod-projected-token"
	agentSessionID   = "01a28aca-4b67-7b70-95e9-33d7e6441d3f"
)

type fakePersons struct {
	mu       sync.Mutex
	accounts map[string]bool
	persons  map[string]string
	err      error
	asked    []string
}

func (f *fakePersons) Rostered(issuer, subject string) bool {
	return f.accounts[issuer+" "+subject]
}

func (f *fakePersons) PersonOfPodForExchange(_ context.Context, token string, pod identity.PodClaims) (string, identity.SandboxAssignment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, token+" "+pod.Issuer+" "+pod.Subject+" "+pod.PodUID)
	if f.err != nil {
		return "", identity.SandboxAssignment{}, f.err
	}
	if person, ok := f.persons[token]; ok {
		return person, identity.SandboxAssignment{}, nil
	}
	return "", identity.SandboxAssignment{}, podperson.ErrPodGone
}

func (f *fakePersons) questions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

func adasPods() *fakePersons {
	return &fakePersons{accounts: map[string]bool{"central " + sessionAccount: true}, persons: map[string]string{adaPodToken: person}}
}

func personPodded(t *testing.T, persons identity.PersonPods) *kubernetes.Provider {
	t.Helper()
	issuers := []oidc.NamedIssuer{{Name: "boxes", URL: boxesIssuer}, {Name: "central", URL: centralIssuer}}
	p, err := kubernetes.New(kubernetes.Config{
		Issuers: issuers, ExchangeIssuers: issuers, ExchangeAudience: exchangeAudience,
		Accounts:   []kubernetes.AccountEntry{{Account: workerAccount, Project: project, Person: person, Issuers: []string{"boxes", "central"}}},
		PersonPods: persons,
	})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	return p
}

func issuedPodToken(iss, account, uid string) map[string]any {
	token := podToken(account, uid)
	token["iss"] = iss
	return token
}

func decidePod(p *kubernetes.Provider, raw string, token map[string]any, session string, projects []string) (exchange.Claims, error) {
	return p.Decide(identity.Trade{
		TokenType: kubernetes.SubjectTokenType, Subject: token, Session: session, Projects: projects,
		Context: context.Background(), Token: raw,
	})
}

func TestAPersonsPodTradesForATokenActingAsItsPerson(t *testing.T) {
	for _, projects := range [][]string{nil, {project, "OTHER"}} {
		persons := adasPods()
		claims, err := decidePod(personPodded(t, persons), adaPodToken, issuedPodToken(centralIssuer, sessionAccount, podUID), agentSessionID, projects)
		want := exchange.Claims{Session: agentSessionID, Person: person, Scope: exchange.ProjectScopePerson, Projects: projects,
			Principal: exchange.PersonPrincipal(person), PersonPod: true}
		if err != nil || !reflect.DeepEqual(claims, want) {
			t.Fatalf("decide(ada's pod naming %v) = %+v, %v; want %+v", projects, claims, err, want)
		}
		if got, wantAsked := persons.questions(), []string{adaPodToken + " central " + sessionAccount + " " + podUID}; !slices.Equal(got, wantAsked) {
			t.Fatalf("the decision was asked %q; want %q", got, wantAsked)
		}
	}
}

func TestAPersonsPodTradesOnlyWhatItsClusterSays(t *testing.T) {
	for _, refusal := range []error{podperson.ErrPodGone, podperson.ErrPodUnowned, podperson.ErrNotEntitled, podperson.ErrRosterUnavailable, podperson.ErrClusterUnavailable} {
		persons := adasPods()
		persons.err = refusal
		claims, err := decidePod(personPodded(t, persons), adaPodToken, issuedPodToken(centralIssuer, sessionAccount, podUID), agentSessionID, nil)
		if !errors.Is(err, refusal) || claims.Person != "" {
			t.Errorf("decide(ada's pod, the decision answering %v) = %+v, %v; want no token, %v", refusal, claims, err, refusal)
		}
	}
}

func TestAPersonsPodIsRefusedWhatItDoesNotProve(t *testing.T) {
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    error
		names   string
	}{
		{"a token bound to no pod", issuedPodToken(centralIssuer, sessionAccount, ""), agentSessionID, exchange.ErrNoPodBinding, sessionAccount},
		{"the account from boxes", issuedPodToken(boxesIssuer, sessionAccount, podUID), agentSessionID, exchange.ErrNoEntry, sessionAccount},
		{"a token of an issuer the exchange does not take", issuedPodToken("https://stranger.example/id/CLUSTER", sessionAccount, podUID), agentSessionID, exchange.ErrNoEntry, sessionAccount},
		{"an account the decision calls no person's pod's", issuedPodToken(centralIssuer, "system:serviceaccount:engineering:legion-worker", podUID), agentSessionID,
			exchange.ErrNoEntry, "system:serviceaccount:engineering:legion-worker"},
		{"a trade naming no session", issuedPodToken(centralIssuer, sessionAccount, podUID), "", exchange.ErrSessionRequired,
			sessionAccount + " is the account of a person's pod, whose token writes under the session its trade names"},
		{"a trade naming a Legion daemon's session", issuedPodToken(centralIssuer, sessionAccount, podUID), fixedSession, exchange.ErrSessionInvalid, sessionAccount},
		{"a trade naming its own enrollment's pod name", issuedPodToken(centralIssuer, sessionAccount, podUID), "pod/" + podUID, exchange.ErrSessionInvalid, sessionAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			persons := adasPods()
			claims, err := decidePod(personPodded(t, persons), adaPodToken, c.token, c.session, nil)
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("decide(%s) = %+v, %v; want %v naming %q", c.name, claims, err, c.want, c.names)
			}
			if asked := persons.questions(); len(asked) != 0 {
				t.Errorf("decide(%s) asked the pod's cluster %q; want nothing", c.name, asked)
			}
		})
	}
}

func TestAnExactEntryAnswersAsBeforeBesideThePersonPods(t *testing.T) {
	persons := adasPods()
	claims, err := decidePod(personPodded(t, persons), "worker-token", issuedPodToken(centralIssuer, workerAccount, podUID), "implementer-g1", nil)
	want := exchange.Claims{Session: "implementer-g1", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, Instance: podUID}
	if err != nil || !reflect.DeepEqual(claims, want) || len(persons.questions()) != 0 {
		t.Fatalf("decide(the exact entry's pod) = %+v, %v, asking %q; want %+v, asking nothing", claims, err, persons.questions(), want)
	}
	if claims, err := decidePod(personPodded(t, nil), adaPodToken, issuedPodToken(centralIssuer, sessionAccount, podUID), agentSessionID, nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Fatalf("decide(ada's pod on a broker with no person pods) = %+v, %v; want ErrNoEntry", claims, err)
	}
}
