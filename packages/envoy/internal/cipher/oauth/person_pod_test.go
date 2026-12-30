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
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	engineeringPods = "system:serviceaccount:engineering:agent-session"
	researchPods    = "system:serviceaccount:research:agent-session"
	agentSession    = "01a28aca-4b67-7b70-95e9-33d7e6441d3f"
)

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
	centralKey := fixtureKey(t, "central-key")
	central.Publish(centralKey)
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
	}, warmedToo(central, centralKey))
	return &personPodFixture{exchangeFixture: f, central: central, centralKey: centralKey, api: cluster, rosters: rosters, persons: persons}
}

func (f *personPodFixture) podOf(t *testing.T, of, namespace, uid, owner string) string {
	t.Helper()
	token := podTokenOfIssuer(t, f.central, f.centralKey, of, uid)
	f.api.AddPod(token, of, namespace, "pod-"+uid, uid, podpersontest.Owned(owner), podAudience)
	return token
}

func (f *personPodFixture) adasPodForm(t *testing.T, uid, session string) url.Values {
	t.Helper()
	return exchangeForm(f.podOf(t, engineeringPods, "engineering", uid, "ada"), oauthwire.SubjectTokenTypeKubernetes, session)
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
	for _, c := range []struct {
		name       string
		says       error
		status     int
		code, hint string
	}{
		{"an end that the call to the cluster meets is refused as an end", serviceends.ErrEnded, http.StatusBadRequest, "invalid_grant", "The operator has ended the pod or the account"},
		{"an end that the call to the cluster cannot read is refused for now", serviceends.ErrUnjudged, http.StatusServiceUnavailable, "temporarily_unavailable", "Whether the operator has ended the pod or the account that this trade comes from could not be read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			token := f.podOf(t, engineeringPods, "engineering", "pod-uid-judged", "ada")
			f.api.Down(c.says)
			defer f.api.Down(nil)
			status, body := f.exchange(t, exchangeForm(token, oauthwire.SubjectTokenTypeKubernetes, agentSession), key)
			refusedSaying(t, status, body, c.status, c.code, c.hint)
		})
	}
	t.Run("an exact entry's pod trades as before", func(t *testing.T) {
		f.registers(t, account, "pod-uid-exact", "implementer-g1")
		f.introspectsAs(t, f.exchanged(t, exchangeForm(f.podToken(t, "pod-uid-exact", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), key), "implementer-g1", person, project)
	})
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestAnAccountASettingNamesIsNoPersonsPod(t *testing.T) {
	t.Parallel()
	f := newPersonPodFixture(t, func(*oauth.Config) {})
	f.persons.Named = map[string]string{researchPods: "BROKER_SERVICES binds it to the service example-fleet"}
	bound := f.podOf(t, researchPods, "research", "pod-uid-bound", "ada")
	status, body := f.exchange(t, exchangeForm(bound, oauthwire.SubjectTokenTypeKubernetes, agentSession), newKey(t))
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "no entry lists the service account "+researchPods)
	f.introspectsAs(t, f.exchanged(t, f.adasPodForm(t, "pod-uid-unbound", agentSession), newKey(t)), agentSession, person, "")
}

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
