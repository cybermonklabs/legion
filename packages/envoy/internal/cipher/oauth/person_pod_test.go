// person_pod_test.go drives the token exchange of a person's pod: a pod of a role namespace's
// shared account on the person pods' cluster, whose owner label names the person it acts for
// (podperson.Persons). Its token acts as that person, as the person's own machine login's does,
// under the session its trade names, held under the person's own principal.
package oauth_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	// engineeringPods and researchPods are the shared accounts every person's pod of the two role
	// namespaces runs as.
	engineeringPods = "system:serviceaccount:engineering:agent-session"
	researchPods    = "system:serviceaccount:research:agent-session"
	// agentSession is the session an agent in a person's pod trades under: its own session id.
	agentSession = "01a28aca-4b67-7b70-95e9-33d7e6441d3f"
)

// personPodFixture is an exchange of two clusters: boxes, the fixture's own, whose tokens the
// fixture's entries take and where any box account can make an account of any name, and central,
// the person pods' cluster, with its API server (cluster) and the roster groups of its two role
// namespaces (rosters), which list ada in engineering and in research.
type personPodFixture struct {
	*exchangeFixture
	central    *oidctest.Issuer
	centralKey *oidctest.Key
	api        *podpersontest.Cluster
	rosters    *groupstest.Directory
	persons    *podperson.Persons
}

func newPersonPodFixture(t *testing.T, adjust func(*oauth.Config)) *personPodFixture {
	t.Helper()
	central := oidctest.New(t)
	centralKey := central.PublishKey(t, "central-key")
	cluster := podpersontest.New()
	rosters := groupstest.New()
	rosters.Set("engineering@example.com", person)
	rosters.Set("research@example.com", person)
	persons := &podperson.Persons{
		Issuer: "central", Rosters: map[string]string{"engineering": "engineering@example.com", "research": "research@example.com"},
		Domain: signInDomain, Audiences: []string{podAudience}, Cluster: cluster, Groups: rosters,
	}
	f := newExchangeFixture(t, adjust, func(id *identities) {
		id.clusters = []oidc.NamedIssuer{{Name: "boxes", URL: id.cluster.URL}, {Name: "central", URL: central.URL()}}
		id.accounts = []kubernetes.AccountEntry{
			{Account: account, Project: project, Person: person, Issuers: []string{"boxes"}},
			{Account: otherAccount, Project: otherProject, Person: otherPerson, Issuers: []string{"boxes"}},
		}
		id.reads = nil
		id.personPods = persons
	})
	return &personPodFixture{exchangeFixture: f, central: central, centralKey: centralKey, api: cluster, rosters: rosters, persons: persons}
}

// podOf is the projected token of a pod of central running as of, bound to uid, which the cluster
// holds as namespace/pod-<uid> with owner as its owner label and accepts the token for.
func (f *personPodFixture) podOf(t *testing.T, of, namespace, uid, owner string) string {
	t.Helper()
	token := podTokenOfIssuer(t, f.central, f.centralKey, of, uid)
	f.api.AddPod(token, of, namespace, "pod-"+uid, uid, podpersontest.Owned(owner), podAudience)
	return token
}

// adasPodForm is the trade of a new pod of ada's in engineering, bound to uid, under session.
func (f *personPodFixture) adasPodForm(t *testing.T, uid, session string) url.Values {
	t.Helper()
	return exchangeForm(f.podOf(t, engineeringPods, "engineering", uid, "ada"), oauthwire.SubjectTokenTypeKubernetes, session)
}

// TestAPersonsPodTradesForItsPersonsToken: a pod whose cluster says ada owns it, of a namespace
// whose roster group lists her, is minted a token that acts as ada, as a token of her own machine
// login does: the person scope, the projects its trade names (none here), and the session its
// trade names. It needs no registration. It records no account and no credential time, since no
// credential of the person's made it, so a resource server that serves a token only with a
// credential time (the model gateway) refuses it.
func TestAPersonsPodTradesForItsPersonsToken(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	answer := f.introspected(t, f.exchanged(t, f.adasPodForm(t, "pod-uid-ada", agentSession), key))
	want := oauthwire.Introspection{Active: true, ClientID: oauthwire.ExchangeClientID, Thumbprint: thumbprint(t, key), Session: agentSession,
		Person: person, PersonPod: true, ProjectScope: oauthwire.ProjectScopePerson, ExpiresAt: answer.ExpiresAt, ValidFor: answer.ValidFor}
	if !reflect.DeepEqual(answer, want) {
		t.Fatalf("Introspect = %+v, want %+v", answer, want)
	}
}

// A pod's token carries its Sandbox's UID only when the cluster proves the pod belongs to that
// Sandbox and the trade names the session the session watch recorded on it, which a move keeps as
// the moving session's own id. The trade's own sandbox_uid and its claims never reach the token.
func TestPersonPodExchangeAttestsOnlyTheReviewedSandbox(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	const (
		bearer     = "reader-test-token"
		apiVersion = "agents.x-k8s.io/v1beta1"
		recorded   = "01a28aca-4b67-7b70-95e9-33d7e6441d3f"
		sibling    = "01a28aca-4b67-7b70-95e9-33d7e6441d41"
		sandboxUID = "886c39bf-f49d-4d66-99db-6f5ac860646f"
		siblingUID = "b3251783-8706-4b53-b01c-8dfd3cd66170"
		recordKey  = "agent-session/recorded-omp-session"
	)
	cutoff := time.Unix(1_800_000_000, 0).UTC()
	created := cutoff.Add(time.Second).Format(time.RFC3339)
	type object map[string]any
	type pod struct {
		name, uid, sandboxName, sandboxUID, session string
	}
	target := pod{"target-pod", "uid-target-pod", "target", sandboxUID, recorded}
	other := pod{"sibling-pod", "uid-sibling-pod", "sibling", siblingUID, sibling}
	token := func(p pod) string {
		claims := f.central.Claims(engineeringPods, podAudience)
		claims["kubernetes.io"] = object{"pod": object{"name": p.name, "uid": p.uid}}
		claims["sandbox_uid"] = siblingUID
		return f.central.Mint(t, f.centralKey, claims)
	}
	targetToken, siblingToken := token(target), token(other)
	owner := func(p pod) object {
		return object{"apiVersion": apiVersion, "kind": "Sandbox", "name": p.sandboxName, "uid": p.sandboxUID, "controller": true}
	}
	for _, row := range []struct {
		name        string
		subject     string
		sandboxHTTP int
		wantUID     string
		change      func(podMetadata, sandbox, sandboxMetadata object, ann map[string]string, form url.Values)
		refusal     string
	}{
		{name: "own recorded session", wantUID: sandboxUID},
		{name: "same person sibling names its own session", subject: siblingToken, wantUID: siblingUID,
			change: func(_, _, _ object, _ map[string]string, form url.Values) {
				form.Set(oauthwire.FormSession, sibling)
			}},
		{name: "same person sibling names the recorded session of another Sandbox", subject: siblingToken},
		{name: "subagent session", change: func(_, _, _ object, _ map[string]string, form url.Values) {
			form.Set(oauthwire.FormSession, "subagent-session")
		}},
		{name: "read-only token", wantUID: sandboxUID, change: func(_, _, _ object, _ map[string]string, form url.Values) {
			form.Set("scope", oauthwire.ScopeRead)
		}},
		{name: "Sandbox missing", sandboxHTTP: http.StatusNotFound},
		{name: "Sandbox read is forbidden", sandboxHTTP: http.StatusForbidden},
		{name: "Sandbox is deleting", change: func(_, _, meta object, _ map[string]string, _ url.Values) {
			meta["deletionTimestamp"] = created
		}},
		{name: "replaced Sandbox", change: func(_, _, meta object, _ map[string]string, _ url.Values) {
			meta["uid"] = siblingUID
		}},
		{name: "Sandbox name mismatch", change: func(_, _, meta object, _ map[string]string, _ url.Values) {
			meta["name"] = other.sandboxName
		}},
		{name: "Sandbox namespace mismatch", change: func(_, _, meta object, _ map[string]string, _ url.Values) {
			meta["namespace"] = "research"
		}},
		{name: "wrong Sandbox kind", change: func(_, s, _ object, _ map[string]string, _ url.Values) {
			s["kind"] = "Job"
		}},
		{name: "wrong Sandbox API group", change: func(_, s, _ object, _ map[string]string, _ url.Values) {
			s["apiVersion"] = "other.example.com/v1beta1"
		}},
		{name: "no recorded session, only the launcher's move proposal", change: func(_, _, _ object, ann map[string]string, _ url.Values) {
			delete(ann, recordKey)
			ann["agent-session/move-of"] = recorded
		}},
		{name: "recorded session in another case", change: func(_, _, _ object, ann map[string]string, _ url.Values) {
			delete(ann, recordKey)
			ann["agent-session/RECORDED-OMP-SESSION"] = recorded
		}},
		{name: "recorded session is no session id", change: func(_, _, _ object, ann map[string]string, form url.Values) {
			ann[recordKey] = "not-a-session-uuid"
			form.Set(oauthwire.FormSession, "not-a-session-uuid")
		}},
		{name: "recorded session with a fan key", change: func(_, _, _ object, ann map[string]string, _ url.Values) {
			ann[recordKey] = recorded + " fan-key"
		}},
		{name: "non-controller reference", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			p["ownerReferences"].([]object)[0]["controller"] = false
		}},
		{name: "wrong owner kind", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			p["ownerReferences"].([]object)[0]["kind"] = "Job"
		}},
		{name: "wrong owner group", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			p["ownerReferences"].([]object)[0]["apiVersion"] = "other.example.com/v1beta1"
		}},
		{name: "missing owner UID", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			delete(p["ownerReferences"].([]object)[0], "uid")
		}},
		{name: "multiple controllers", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			p["ownerReferences"] = []object{owner(target), owner(other)}
		}},
		{name: "pre-fence Pod", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			p["creationTimestamp"] = cutoff.Add(-time.Second).Format(time.RFC3339)
		}},
		{name: "Pod created at cutoff", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			p["creationTimestamp"] = cutoff.Format(time.RFC3339)
		}},
		{name: "undated Pod", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			delete(p, "creationTimestamp")
		}},
		{name: "namespace without attestation"},
		{name: "substituted Pod", refusal: "is now another pod", change: func(p, _, _ object, _ map[string]string, _ url.Values) {
			p["uid"] = other.uid
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			subject, held := targetToken, target
			if row.subject != "" {
				subject, held = row.subject, other
			}
			form := exchangeForm(subject, oauthwire.SubjectTokenTypeKubernetes, recorded)
			form.Set("sandbox_uid", siblingUID)
			ann := map[string]string{recordKey: held.session}
			podMetadata := object{
				"name": held.name, "namespace": "engineering", "uid": held.uid, "creationTimestamp": created,
				"labels": object{"agent-session/owner": "ada"}, "ownerReferences": []object{owner(held)},
			}
			sandboxMetadata := object{"name": held.sandboxName, "namespace": "engineering", "uid": held.sandboxUID, "annotations": ann}
			sandbox := object{"apiVersion": apiVersion, "kind": "Sandbox", "metadata": sandboxMetadata}
			if row.change != nil {
				row.change(podMetadata, sandbox, sandboxMetadata, ann, form)
			}
			mux := http.NewServeMux()
			mux.HandleFunc("POST /apis/authentication.k8s.io/v1/tokenreviews", func(w http.ResponseWriter, r *http.Request) {
				var review struct {
					Spec struct {
						Token     string
						Audiences []string
					}
				}
				if json.NewDecoder(r.Body).Decode(&review) != nil || review.Spec.Token != subject ||
					len(review.Spec.Audiences) != 1 || review.Spec.Audiences[0] != podAudience {
					http.Error(w, "unexpected review", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(object{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenReview", "status": object{
					"authenticated": true, "audiences": []string{podAudience},
					"user": object{"username": engineeringPods, "extra": map[string][]string{
						"authentication.kubernetes.io/pod-name": {held.name},
						"authentication.kubernetes.io/pod-uid":  {held.uid},
					}},
				}})
			})
			mux.HandleFunc("GET /api/v1/namespaces/engineering/pods/"+held.name, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(object{"apiVersion": "v1", "kind": "Pod", "metadata": podMetadata})
			})
			mux.HandleFunc("GET /apis/"+apiVersion+"/namespaces/engineering/sandboxes/"+held.sandboxName, func(w http.ResponseWriter, _ *http.Request) {
				if row.sandboxHTTP != 0 {
					w.WriteHeader(row.sandboxHTTP)
					return
				}
				_ = json.NewEncoder(w).Encode(sandbox)
			})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+bearer {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				mux.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			f.persons.Cluster = &podperson.APIServer{
				URL: server.URL, HTTP: server.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: bearer}),
			}
			f.persons.SandboxAttestedAfter = nil
			if row.name != "namespace without attestation" {
				f.persons.SandboxAttestedAfter = map[string]time.Time{"engineering": cutoff}
			}
			key := newKey(t)
			if row.refusal != "" {
				status, body := f.exchange(t, form, key)
				refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", row.refusal)
				return
			}
			answer := f.introspected(t, f.exchanged(t, form, key))
			wantScope := oauthwire.ProjectScopePerson
			if form.Get("scope") == oauthwire.ScopeRead {
				wantScope = oauthwire.ProjectScopeReadPerson
			}
			if !answer.Active || !answer.PersonPod || answer.Person != person ||
				answer.Session != form.Get(oauthwire.FormSession) || answer.ProjectScope != wantScope {
				t.Fatalf("introspection = %+v, want active person Pod for %s under %s with scope %s",
					answer, person, form.Get(oauthwire.FormSession), wantScope)
			}
			assertSandboxClaim(t, answer, row.wantUID)
		})
	}

	t.Run("box token does not carry request evidence", func(t *testing.T) {
		key := newKey(t)
		form := exchangeForm(f.devBoxToken(t, key, person), oauthwire.SubjectTokenTypeAccessToken, recorded)
		form.Set("sandbox_uid", sandboxUID)
		assertSandboxClaim(t, f.introspected(t, f.exchanged(t, form, key)), "")
	})
	t.Run("token bound to no Pod", func(t *testing.T) {
		raw := f.central.Mint(t, f.centralKey, f.central.Claims(engineeringPods, podAudience))
		status, body := f.exchange(t, exchangeForm(raw, oauthwire.SubjectTokenTypeKubernetes, recorded), newKey(t))
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "bound to no pod")
	})
}

// assertSandboxClaim holds an introspection to its sandbox_uid on the wire, absent when uid is "".
func assertSandboxClaim(t *testing.T, answer oauthwire.Introspection, uid string) {
	t.Helper()
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	if got, present := wire["sandbox_uid"]; uid == "" && present || uid != "" && string(got) != `"`+uid+`"` {
		t.Errorf("introspection sandbox_uid = %s, want %q (absent when empty)", got, uid)
	}
}

// TestAPersonsPodIsItsPersonOnEnvoyAsItsBoxIs: Envoy reads a person's pod's token as the person's
// own (ciphertoken.Caller.Principal, person:<email>), the principal it reads the person's dev box
// token as, and never as an entry's acting for the person (named:<projects>:<email>). Envoy's
// role handover and Dispatch's reply routing each compare the principal a session last registered
// as, so a session moved from the person's box into a pod registers as the same principal, hands
// its messages over to its successor and answers its own deliveries, as a session moved between
// two of the person's boxes does (the listener's TestTheHandoverGateHandsOverOnlyBetweenSessionsOfOnePrincipal
// and Dispatch's TestASuccessorsReplyIsHeldToThePrincipalTheListenerNamesIt, rows of a session
// moved from a box into a pod).
func TestAPersonsPodIsItsPersonOnEnvoyAsItsBoxIs(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	box, pod := newKey(t), newKey(t)
	principalOf := func(what, token string) string {
		t.Helper()
		caller, err := ciphertoken.SessionCaller(f.introspected(t, token))
		if err != nil {
			t.Fatalf("SessionCaller(%s's token): %v", what, err)
		}
		return caller.Principal()
	}
	boxPrincipal := principalOf("the dev box", f.exchanged(t, exchangeForm(f.devBoxToken(t, box, person), oauthwire.SubjectTokenTypeAccessToken, agentSession), box))
	podPrincipal := principalOf("the pod", f.exchanged(t, f.adasPodForm(t, "pod-uid-moved", agentSession), pod))
	if want := "person:" + person; boxPrincipal != want || podPrincipal != want {
		t.Fatalf("Envoy reads the box's token as %q and the pod's as %q; want both %q", boxPrincipal, podPrincipal, want)
	}
}

// TestAPersonsPodNamesOnlyProjectsItsPersonSees: a person's pod's trade names the projects its
// session works on, and the exchange holds them to what Dispatch says the person sees, as it holds
// a token of the person's own machine login (projectaccess.Visible). A project the person sees is
// minted on the token; one the person does not see is refused, naming it, and mints nothing.
func TestAPersonsPodNamesOnlyProjectsItsPersonSees(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(c *oauth.Config) { c.Exchange.Projects = newFakeAccess() })
	f.introspectsAs(t, f.exchanged(t, withProjects(f.adasPodForm(t, "pod-uid-seen", agentSession), project), newKey(t)), agentSession, person, project)
	before := f.count(t, "oauth_access_tokens")
	status, body := f.exchange(t, withProjects(f.adasPodForm(t, "pod-uid-unseen", agentSession), "SECRET"), newKey(t))
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: SECRET.")
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("access tokens after the refused trade = %d, want the %d there were", after, before)
	}
}

// TestAPersonsPodTradesOnlyWhatItsClusterSays: the exchange keys on the one decision that a
// person's pod's login and enrollment key on (podperson.Persons.PersonOfPod). A pod the cluster no
// longer holds, a pod whose owner label names nobody, an owner the namespace's roster group does
// not list (the roster check), the shared account from boxes, a token bound to no pod, a token of
// an issuer the exchange does not take, and an account of a namespace no roster names are each
// refused 400 invalid_request with no access token; a cluster that cannot be asked is refused 503
// temporarily_unavailable, which a client asks again on. The exchange's own entries trade as
// before.
func TestAPersonsPodTradesOnlyWhatItsClusterSays(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	stranger := oidctest.New(t)
	strangerKey := stranger.PublishKey(t, "stranger-key")
	gone := f.podOf(t, engineeringPods, "engineering", "pod-uid-gone", "ada")
	f.exchanged(t, exchangeForm(gone, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
	f.api.DeletePod("engineering", "pod-pod-uid-gone")
	for _, c := range []struct {
		name, token, says string
	}{
		{"a pod the cluster no longer holds", gone, "the cluster does not accept"},
		{"a pod whose owner label names nobody", f.podOf(t, engineeringPods, "engineering", "pod-uid-unowned", ""), "label names no person"},
		{"an owner the roster group does not list", f.podOf(t, engineeringPods, "engineering", "pod-uid-mallory", "mallory"), "does not list mallory@example.com"},
		{"the shared account from boxes", podTokenOfIssuer(t, f.cluster, f.clusterKey, engineeringPods, "pod-uid-boxes"), "no entry lists the service account " + engineeringPods},
		{"a central token bound to no pod", f.central.Mint(t, f.centralKey, f.central.Claims(engineeringPods, podAudience)), "bound to no pod"},
		{"a token of an issuer the exchange does not take", podTokenOfIssuer(t, stranger, strangerKey, engineeringPods, "pod-uid-stranger"),
			"Claim 'iss' from token names no issuer this broker's exchange takes."},
		{"an account of a namespace no roster names", f.podOf(t, "system:serviceaccount:sandbox:agent-session", "sandbox", "pod-uid-sandbox", "ada"),
			"no entry lists the service account system:serviceaccount:sandbox:agent-session"},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			status, body := f.exchange(t, exchangeForm(c.token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", c.says)
		})
	}
	t.Run("a cluster that cannot be asked is refused for now", func(t *testing.T) {
		token := f.podOf(t, engineeringPods, "engineering", "pod-uid-down", "ada")
		f.api.Down(errors.New("the API server is down"))
		defer f.api.Down(nil)
		status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "could not be asked whom this pod acts for")
	})
	t.Run("an exact entry's pod trades as before", func(t *testing.T) {
		f.registers(t, account, "pod-uid-exact", "implementer-g1")
		f.introspectsAs(t, f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-exact", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key), "implementer-g1", person, project)
	})
}

// TestAPersonsPodsSessionIsItsPersons: a person's pod's session name is held under its person's
// own principal, the holder of the person's machine logins. So another identity's name is refused
// it; a second pod of the person, of another role namespace, takes over the name the first pod
// traded under, as a session resumed in a new pod does; and a pod takes over the name the person's
// dev box traded under, as a session moved from the box into a pod does. A trade naming no session
// is refused naming the person's pod's account, since no entry lists it.
func TestAPersonsPodsSessionIsItsPersons(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	t.Run("a name another identity holds is refused", func(t *testing.T) {
		f.registers(t, otherAccount, "pod-uid-other", "held-session")
		f.exchanged(t, exchangeForm(f.podTokenOf(t, otherAccount, "pod-uid-other"), oauthwire.SubjectTokenTypeKubernetes, "held-session"), newKey(t))
		status, body := f.exchange(t, f.adasPodForm(t, "pod-uid-ada", "held-session"), newKey(t))
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_grant", "The session name 'held-session' belongs to another identity")
	})
	t.Run("a second pod of the person takes over the first pod's name", func(t *testing.T) {
		f.exchanged(t, f.adasPodForm(t, "pod-uid-first", agentSession), newKey(t))
		second := f.podOf(t, researchPods, "research", "pod-uid-second", "ada")
		f.introspectsAs(t, f.exchanged(t, exchangeForm(second, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t)), agentSession, person, "")
	})
	t.Run("a pod takes over the name the person's dev box traded under", func(t *testing.T) {
		box := newKey(t)
		f.exchanged(t, exchangeForm(f.devBoxToken(t, box, person), oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), box)
		f.introspectsAs(t, f.exchanged(t, f.adasPodForm(t, "pod-uid-moved", "ada-devbox"), newKey(t)), "ada-devbox", person, "")
	})
	t.Run("a trade naming no session is refused naming the person's pod's account", func(t *testing.T) {
		status, body := f.exchange(t, f.adasPodForm(t, "pod-uid-nameless", ""), newKey(t))
		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", engineeringPods+" is the account of a person's pod, whose token writes under the session its trade names")
	})
}

// TestARestrictedMembersPersonPodIsRefused: a person's pod's token acts as its person, which a
// restricted member's token never does: a restricted member's own machine login is held to one
// project under the named scope instead (exchange.Set.Machine). So where the exchange checks
// people against Dispatch, the trade of a pod that acts for a restricted member is refused, naming
// the person, whether it names no project or one the person sees.
func TestARestrictedMembersPersonPodIsRefused(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	f := newPersonPodFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	for what, form := range map[string]url.Values{
		"naming no project":        f.adasPodForm(t, "pod-uid-none", agentSession),
		"naming a project it sees": withProjects(f.adasPodForm(t, "pod-uid-one", agentSession), project),
	} {
		t.Run(what, func(t *testing.T) {
			status, body := f.exchange(t, form, newKey(t))
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "the pod acts for "+person+", a restricted member")
		})
	}
}

// TestAPersonsPodMintsNothingWhileDispatchCannotSayWhoItsPersonIs: the exchange asks Dispatch what
// kind of member a person's pod's person is before it mints (personPodKind), as it asks for a
// machine login, and never mints unchecked: while Dispatch cannot be asked, the trade is refused
// temporarily_unavailable, a project named or none, and mints nothing. Once Dispatch answers, the
// same trade mints. The person is read from the pod's label, and no operator's entry chose them,
// so the unchecked mint of an operator's entry naming no project does not apply.
func TestAPersonsPodMintsNothingWhileDispatchCannotSayWhoItsPersonIs(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.down = true
	f := newPersonPodFixture(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	before := f.count(t, "oauth_access_tokens")
	token := f.podOf(t, engineeringPods, "engineering", "pod-uid-down", "ada")
	for _, projects := range []string{"", project} {
		status, body := f.exchange(t, withProjects(exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), projects), newKey(t))
		refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked what kind of member")
	}
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("access tokens while Dispatch is down = %d, want the %d there were", after, before)
	}
	access.set(func(a *fakeAccess) { a.down = false })
	f.introspectsAs(t, f.exchanged(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t)), agentSession, person, "")
}

// TestAnAccountASettingNamesIsNoPersonsPod: an account a service setting names
// (BROKER_SERVICE_LOGINS, BROKER_SERVICES or BROKER_POD_OPERATORS, which podperson.Persons.Named
// answers) is that setting's at every decision, the exchange's included, whatever namespace it is
// in. So a pod of the research namespace's shared account, which a service setting binds, trades
// for no person's token though its owner label names ada and the research roster lists her, and
// is refused as an account no entry lists. A pod of the engineering namespace, whose account no
// setting names, still trades for ada's.
func TestAnAccountASettingNamesIsNoPersonsPod(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	f.persons.Named = map[string]string{researchPods: "BROKER_SERVICES binds it to the service example-fleet"}
	bound := f.podOf(t, researchPods, "research", "pod-uid-bound", "ada")
	status, body := f.exchange(t, exchangeForm(bound, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t))
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "no entry lists the service account "+researchPods)
	f.introspectsAs(t, f.exchanged(t, f.adasPodForm(t, "pod-uid-unbound", agentSession), newKey(t)), agentSession, person, "")
}

// TestPersonPodTradeRetriesWhenRosterIsStale checks that a stale roster gives a retryable refusal
// without minting a token, and that the same trade succeeds after the roster is refreshed.
func TestPersonPodTradeRetriesWhenRosterIsStale(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	token := f.podOf(t, engineeringPods, "engineering", "pod-uid-stale", "ada")
	key := newKey(t)
	before := f.count(t, "oauth_access_tokens")
	f.rosters.MarkStale("engineering@example.com")
	status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
	refusedSaying(t, status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "roster")
	if after := f.count(t, "oauth_access_tokens"); after != before {
		t.Fatalf("stale roster minted %d tokens; want %d", after, before)
	}
	f.rosters.Set("engineering@example.com", person)
	f.introspectsAs(t, f.exchanged(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key), agentSession, person, "")
}

// TestAPersonsPodIgnoresEveryIdentityItsRequestNames: the person a pod's token acts for comes from
// the pod decision alone, never from the request. A trade that names another person in a form
// field, whatever the field is called, still mints for the person the pod's cluster and roster
// name.
func TestAPersonsPodIgnoresEveryIdentityItsRequestNames(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"person", "operator", "owner", "email", "agent-session/owner"} {
		t.Run(field, func(t *testing.T) {
			f := newPersonPodFixture(t, func(*oauth.Config) {})
			form := f.adasPodForm(t, "pod-uid-request-identity", agentSession)
			form.Set(field, otherPerson)
			f.introspectsAs(t, f.exchanged(t, form, newKey(t)), agentSession, person, "")
		})
	}
}

// TestAPersonsPodStopsTradingOnceItsRosterDropsItsPerson: the roster is read at each trade, so a
// pod whose person the namespace's roster group no longer lists mints nothing from then on, and
// trades again once the roster lists them.
func TestAPersonsPodStopsTradingOnceItsRosterDropsItsPerson(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	form := f.adasPodForm(t, "pod-uid-roster-removal", agentSession)
	f.exchanged(t, form, key)
	before := f.count(t, "oauth_access_tokens")
	f.rosters.Set("engineering@example.com")
	status, body := f.exchange(t, form, key)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "does not list "+person)
	if got := f.count(t, "oauth_access_tokens"); got != before {
		t.Fatalf("access tokens after the roster dropped %s = %d, want the %d there were", person, got, before)
	}
	f.rosters.Set("engineering@example.com", person)
	f.introspectsAs(t, f.exchanged(t, form, key), agentSession, person, "")
}

// TestAPersonsPodTokenIsRefusedPastItsOwnLife: a projected token the cluster would accept is still
// the exchange's subject token, so one that has expired, and one whose life is longer than the
// exchange takes, mint nothing.
func TestAPersonsPodTokenIsRefusedPastItsOwnLife(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"expired", "too-long-lived"} {
		t.Run(when, func(t *testing.T) {
			f := newPersonPodFixture(t, func(*oauth.Config) {})
			uid := "pod-uid-" + when
			claims := f.central.Claims(engineeringPods, podAudience)
			claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
			now := time.Now()
			claims["iat"] = now.Add(-30 * time.Minute).Unix()
			if when == "expired" {
				claims["exp"] = now.Add(-10 * time.Minute).Unix()
			} else {
				claims["exp"] = now.Add(48 * time.Hour).Unix()
			}
			token := f.central.Mint(t, f.centralKey, claims)
			f.api.AddPod(token, engineeringPods, "engineering", "pod-"+uid, uid, podpersontest.Owned("ada"), podAudience)
			status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t))
			if status != http.StatusBadRequest || body["access_token"] != nil {
				t.Fatalf("a %s subject token traded: status %d, error %v", when, status, body["error"])
			}
			if got := f.count(t, "oauth_access_tokens"); got != 0 {
				t.Fatalf("a %s subject token minted %d tokens; want none", when, got)
			}
		})
	}
}
