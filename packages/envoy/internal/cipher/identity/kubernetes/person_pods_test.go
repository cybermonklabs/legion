package kubernetes_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/oidc"
)

// The person pods' exchange fixtures. The exchange takes the tokens of two clusters: central, the
// person pods' cluster, and boxes, where any box account can make an account of any name.
const (
	centralIssuer    = "https://central.example/id/CLUSTER"
	boxesIssuer      = "https://boxes.example/id/CLUSTER"
	exchangeAudience = "example-exchange"
	// sessionAccount is the one account every person's pod of the engineering namespace runs as.
	sessionAccount = "system:serviceaccount:engineering:agent-session"
	// adaPodToken is ada's pod's projected token as its trade carries it.
	adaPodToken    = "ada-pod-projected-token"
	agentSessionID = "01a28aca-4b67-7b70-95e9-33d7e6441d3f"
)

// fakePersons is the broker's decision of whom a person's pod acts for, as the provider asks it:
// the accounts it calls a person's pod's, by issuer name, and the person of each pod token it
// accepts. It records each token and pod it is asked about.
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

// adasPods is the decision that calls central's sessionAccount a person's pod's and adaPodToken
// ada's pod's token.
func adasPods() *fakePersons {
	return &fakePersons{accounts: map[string]bool{"central " + sessionAccount: true}, persons: map[string]string{adaPodToken: person}}
}

// personPodded is the provider of both clusters' tokens, one exact account entry beside persons,
// which takes both clusters' tokens.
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

// issuedPodToken is podToken signed by the issuer of iss.
func issuedPodToken(iss, account, uid string) map[string]any {
	token := podToken(account, uid)
	token["iss"] = iss
	return token
}

// decidePod is a pod's trade of the raw token raw, of the claims token, naming session and
// projects, as the exchange hands it over: with the request's context and the raw token.
func decidePod(p *kubernetes.Provider, raw string, token map[string]any, session string, projects []string) (exchange.Claims, error) {
	return p.Decide(identity.Trade{
		TokenType: kubernetes.SubjectTokenType, Subject: token, Session: session, Projects: projects,
		Context: context.Background(), Token: raw,
	})
}

// TestAPersonsPodTradesForATokenActingAsItsPerson: a pod no entry lists, whose account the
// broker's decision calls a person's pod's, trades for a token that acts as the person the pod's
// cluster says it acts for, as a token of the person's own machine login does: the person scope,
// the projects its trade names (none or more; the exchange holds them to what Dispatch says the
// person sees), and the session its trade names, held under the person's own principal with no
// registration (no Instance). The decision is asked about the raw token and the pod it is bound
// to, by the name of the issuer that signed it, so the cluster reviews the very token traded.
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

// TestAPersonsPodTradesOnlyWhatItsClusterSays: the decision's refusal is the trade's, whatever it
// is: a pod that is gone, a pod whose owner label names nobody, an owner the namespace's roster
// group does not list (the roster check), and a cluster that cannot be asked. No such trade mints.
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

// TestAPersonsPodIsRefusedWhatItDoesNotProve: a token bound to no pod proves only that the account
// exists, so it acts for nobody; a token of boxes, where any box account can make an account of
// that name, of an issuer the exchange does not take, or of an account the decision calls no
// person's pod's, is refused as an account no entry lists; each without asking the pod's cluster.
// The session is the trade's own, so a trade naming none is refused naming the person's pod
// account, since no entry lists it; one naming a Legion daemon's session is refused as a person's
// machine login's is; and one naming the pod/<UID> name its own enrollment writes under is refused
// too, which is why a person's pod's enrollment and its trade never claim one name. None of the
// three asks the cluster.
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

// TestAnExactEntryAnswersAsBeforeBesideThePersonPods: an account BROKER_EXCHANGE_ACCOUNTS lists is
// answered by its entry, as with no person pods, without asking the decision: its project, its
// account's principal and the pod uid a registration has to name. A broker with no person pods
// exchanges no pod its entries do not list.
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
