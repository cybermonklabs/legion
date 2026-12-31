package podperson_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

const brokerBearer = "broker-" + "reader-token"

func apiServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) *podperson.APIServer {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+brokerBearer {
			http.Error(w, `{"kind":"Status","code":401}`, http.StatusUnauthorized)
			return
		}
		handle(w, r)
	}))
	t.Cleanup(server.Close)
	return &podperson.APIServer{URL: server.URL, HTTP: server.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: brokerBearer})}
}

func TestReviewTokenCreatesATokenReview(t *testing.T) {
	var sent struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Spec       struct {
			Token     string   `json:"token"`
			Audiences []string `json:"audiences"`
		} `json:"spec"`
	}
	server := apiServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apis/authentication.k8s.io/v1/tokenreviews" {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"TokenReview","status":{"authenticated":true,
			"user":{"username":"` + session + `","uid":"sa-uid","groups":["system:serviceaccounts"],
			"extra":{"authentication.kubernetes.io/pod-name":["` + adaPodName + `"],"authentication.kubernetes.io/pod-uid":["` + adaPodUID + `"]}},
			"audiences":["agent-secrets","unrequested"]}}`))
	})
	review, err := server.ReviewToken(t.Context(), adaToken, []string{"agent-secrets", "broker-exchange"})
	if err != nil {
		t.Fatalf("ReviewToken: %v", err)
	}
	want := podperson.Review{Authenticated: true, Username: session, UserUID: "sa-uid",
		PodName: adaPodName, PodUID: adaPodUID, Audiences: []string{"agent-secrets"}}
	if !reflect.DeepEqual(review, want) {
		t.Errorf("ReviewToken = %+v, want %+v", review, want)
	}
	if sent.APIVersion != "authentication.k8s.io/v1" || sent.Kind != "TokenReview" || sent.Spec.Token != adaToken ||
		strings.Join(sent.Spec.Audiences, ",") != "agent-secrets,broker-exchange" {
		t.Errorf("the review sent %+v, want a TokenReview of the token and both audiences", sent)
	}
}

func TestReviewTokenReadsAnUnauthenticatedToken(t *testing.T) {
	server := apiServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"kind":"TokenReview","status":{"authenticated":false,"error":"pod \"ada-agent-0\" not found"}}`))
	})
	review, err := server.ReviewToken(t.Context(), adaToken, []string{"agent-secrets"})
	if err != nil || review.Authenticated {
		t.Fatalf("ReviewToken(a deleted pod's token) = %+v, %v; want not authenticated and no error", review, err)
	}
}

func TestReviewTokenNeedsAnAudienceItSent(t *testing.T) {
	for _, row := range []struct {
		name      string
		audiences string
		want      bool
	}{
		{"another audience", `,"audiences":["other"]`, false},
		{"an empty list", `,"audiences":[]`, false},
		{"no status.audiences", ``, false},
		{"the second audience sent", `,"audiences":["broker-exchange"]`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := apiServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"TokenReview","status":{"authenticated":true,
					"user":{"username":"` + session + `","extra":{"authentication.kubernetes.io/pod-name":["` + adaPodName + `"],
					"authentication.kubernetes.io/pod-uid":["` + adaPodUID + `"]}}` + row.audiences + `}}`))
			})
			review, err := server.ReviewToken(t.Context(), adaToken, []string{"agent-secrets", "broker-exchange"})
			if err != nil || review.Authenticated != row.want {
				t.Fatalf("ReviewToken(an answer with %s) = %+v, %v; want authenticated %v and no error", row.name, review, err, row.want)
			}
		})
	}
}

func TestPodReadsTheNamedPod(t *testing.T) {
	server := apiServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/engineering/pods/"+adaPodName:
			_, _ = w.Write([]byte(`{"kind":"Pod","metadata":{"name":"` + adaPodName + `","namespace":"engineering","uid":"` + adaPodUID + `","labels":{"` + podperson.OwnerLabel + `":"ada","app":"agent"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","code":404,"reason":"NotFound"}`))
		}
	})
	pod, err := server.Pod(t.Context(), "engineering", adaPodName)
	if err != nil || pod.UID != adaPodUID || pod.Labels[podperson.OwnerLabel] != "ada" {
		t.Fatalf("Pod(engineering/%s) = %+v, %v; want its UID and owner label", adaPodName, pod, err)
	}
	if _, err := server.Pod(t.Context(), "engineering", "gone-0"); !errors.Is(err, podperson.ErrPodNotFound) {
		t.Fatalf("Pod(a pod the API server does not hold) = %v, want ErrPodNotFound", err)
	}
}

func TestASandboxReadIsAbsentOnlyWhenTheAPIServerSaysNotFound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		want       error
	}{
		{name: "the API server's NotFound status", body: `{"kind":"Status","code":404,"reason":"NotFound"}`, want: podperson.ErrPodNotFound},
		{name: "a route the API server does not serve", body: "404 page not found", want: podperson.ErrClusterUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := apiServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(row.body))
			})
			if _, err := server.Sandbox(t.Context(), "engineering", "ada-session"); !errors.Is(err, row.want) {
				t.Fatalf("Sandbox(engineering/ada-session) answered 404 %q = %v, want %v", row.body, err, row.want)
			}
		})
	}
}

func TestTheAPIServersRefusalsAreUnavailable(t *testing.T) {
	followed := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	t.Cleanup(elsewhere.Close)
	for _, row := range []struct {
		name   string
		answer func(w http.ResponseWriter, r *http.Request)
		says   string
	}{
		{"a refusal of the broker's account", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","code":403,"reason":"Forbidden"}`))
		}, "403"},
		{"a server error", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, "500"},
		{"a redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
		}, "307"},
		{"an answer that is no object", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`not json`)) }, "no JSON object"},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := apiServer(t, row.answer)
			_, err := server.ReviewToken(t.Context(), adaToken, []string{"agent-secrets"})
			if !errors.Is(err, podperson.ErrClusterUnavailable) || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("ReviewToken = %v; want ErrClusterUnavailable saying %q", err, row.says)
			}
			if strings.Contains(err.Error(), adaToken) || strings.Contains(err.Error(), brokerBearer) {
				t.Errorf("the error %q quotes a token", err)
			}
		})
	}
	if followed {
		t.Error("the client followed the redirect, carrying the broker's token to another host")
	}
	noToken := &podperson.APIServer{URL: "http://127.0.0.1:9", HTTP: http.DefaultClient, Source: oauth2.StaticTokenSource(&oauth2.Token{})}
	if _, err := noToken.Pod(t.Context(), "engineering", adaPodName); !errors.Is(err, podperson.ErrClusterUnavailable) {
		t.Errorf("Pod with no token of the broker's account = %v, want ErrClusterUnavailable", err)
	}
}

const (
	managedTestReservation = "16f8b7b4-20a0-40e1-a729-41cda63bfd44"
	managedTestSandboxUID  = "sandbox-uid"
)

func TestManagedPersonalExchangeAttestsTheWatchAssignment(t *testing.T) {
	t.Parallel()
	const recorded = "bd32d7c2-9c0c-4a78-874a-3b3f160ea760"
	for _, row := range []struct {
		name, podRecord, sandboxRecord, want string
	}{
		{"matching Watch IDs", recorded, recorded, recorded},
		{"before Watch records", "", "", ""},
		{"only the Pod has the record", recorded, "", ""},
		{"only the Sandbox has the record", "", recorded, ""},
		{"Watch records disagree", managedTestReservation, recorded, ""},
		{"malformed Watch IDs", "invalid", "invalid", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			persons := managedPersonalFixture(t, row.podRecord, row.sandboxRecord, "", "")
			recipient, err := persons.ManagedRecipient(t.Context(), adaToken, adaPod())
			if err != nil || recipient == nil || recipient.Owner != "ada@example.com" || recipient.Launcher != "bob@example.com" ||
				recipient.Session != managedTestReservation || recipient.Parent.UID != managedTestSandboxUID {
				t.Fatalf("managed login = %+v, %v; want the original owner, launcher, reservation and Sandbox", recipient, err)
			}
			person, assignment, err := persons.ManagedForExchange(t.Context(), adaToken, adaPod(), "broker-exchange")
			if err != nil || person != "ada@example.com" {
				t.Fatalf("managed exchange = %q, %+v, %v; want the verified launch owner", person, assignment, err)
			}
			want := identity.SandboxAssignment{}
			if row.want != "" {
				want = identity.SandboxAssignment{UID: managedTestSandboxUID, Session: row.want}
			}
			if assignment != want || assignment.Attested(recorded) != (row.want != "") {
				t.Errorf("managed exchange assignment = %+v; want %+v", assignment, want)
			}
			if assignment.Attested(managedTestReservation) {
				t.Error("managed exchange attested the launch reservation")
			}
		})
	}
}

// TestManagedPersonalExchangeComparesTheHeldRecipient: an exchange of a managed Pod answers while
// every live enrollment of the Pod holds the recipient the exchange verifies now. A held recipient
// that differs refuses it ErrManagedPodUnverified, and a failed read of the enrollments refuses it
// with that error.
func TestManagedPersonalExchangeComparesTheHeldRecipient(t *testing.T) {
	t.Parallel()
	persons := managedPersonalFixture(t, "", "", "", "")
	recipient, err := persons.ManagedRecipient(t.Context(), adaToken, adaPod())
	if err != nil || recipient == nil {
		t.Fatalf("managed login = %+v, %v; want the verified recipient", recipient, err)
	}
	var asked []identity.PodClaims
	held := []*podperson.Recipient{recipient}
	persons.HeldRecipients = func(_ context.Context, claims identity.PodClaims) ([]*podperson.Recipient, error) {
		asked = append(asked, claims)
		return held, nil
	}
	if person, _, err := persons.ManagedForExchange(t.Context(), adaToken, adaPod(), "broker-exchange"); err != nil || person != "ada@example.com" {
		t.Fatalf("exchange with the held recipient = %q, %v; want the verified launch owner", person, err)
	}
	if len(asked) != 1 || asked[0].PodUID != adaPod().PodUID || asked[0].Subject != adaPod().Subject || asked[0].Issuer != adaPod().Issuer {
		t.Fatalf("HeldRecipients was asked %+v; want one read for the exchanged Pod", asked)
	}
	other := *recipient
	other.Launcher = "carol@example.com"
	held = []*podperson.Recipient{recipient, &other}
	if person, _, err := persons.ManagedForExchange(t.Context(), adaToken, adaPod(), "broker-exchange"); !errors.Is(err, podperson.ErrManagedPodUnverified) || person != "" {
		t.Fatalf("exchange with a different held recipient = %q, %v; want ErrManagedPodUnverified", person, err)
	}
	unread := errors.New("the enrollments could not be read")
	persons.HeldRecipients = func(context.Context, identity.PodClaims) ([]*podperson.Recipient, error) { return nil, unread }
	if person, _, err := persons.ManagedForExchange(t.Context(), adaToken, adaPod(), "broker-exchange"); !errors.Is(err, unread) || person != "" {
		t.Fatalf("exchange with an unread enrollment = %q, %v; want the read's error", person, err)
	}
}

func TestManagedPersonalRecipientRejectsAnUnconfiguredPlacementCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, marker, value string
	}{
		{"manager UID", "agent-session/placement-manager-uid", "manager-uid"},
		{"origin", "kueue.x-k8s.io/multikueue-origin", "theorem-multikueue"},
		{"prebuilt Workload", "kueue.x-k8s.io/prebuilt-workload-name", "some-workload"},
	} {
		t.Run(row.name, func(t *testing.T) {
			persons := managedPersonalFixture(t, "", "", row.marker, row.value)
			if recipient, err := persons.ManagedRecipient(t.Context(), adaToken, adaPod()); !errors.Is(err, podperson.ErrManagedPodUnverified) || recipient != nil {
				t.Fatalf("managed login = %+v, %v; want refusal for a marked placement copy", recipient, err)
			}
		})
	}
}

func TestManagedPersonalRecipientRefusesAnAdoptedLaunchChain(t *testing.T) {
	t.Parallel()
	claim := podperson.OwnerReference{APIVersion: "extensions.agents.x-k8s.io/v1beta1", Kind: "SandboxClaim", Name: "claim", UID: "claim-uid", Controller: true}
	for _, row := range []struct {
		name    string
		edit    func(o managedFixtureObjects)
		refused bool
	}{
		{"a legacy pod-name annotation on the Pod", func(o managedFixtureObjects) { o.podNotes["agents.x-k8s.io/pod-name"] = "warm-0" }, true},
		{"an adoptable label on the Pod", func(o managedFixtureObjects) { o.podLabels["agents.x-k8s.io/adoptable"] = "true" }, true},
		{"the warm launch type on the Pod", func(o managedFixtureObjects) { o.podLabels["agents.x-k8s.io/launch-type"] = "warm" }, true},
		{"a warm pool on the Sandbox", func(o managedFixtureObjects) { o.boxLabels["agents.x-k8s.io/warm-pool-sandbox"] = "pool" }, true},
		{"an adoptable mark in the Pod template", func(o managedFixtureObjects) { o.templateNotes["agents.x-k8s.io/adoptable"] = "true" }, true},
		{"an owner of the Sandbox", func(o managedFixtureObjects) { o.boxMeta["ownerReferences"] = []podperson.OwnerReference{claim} }, true},
		{"a second owner of the Pod", func(o managedFixtureObjects) {
			refs := o.podMeta["ownerReferences"].([]podperson.OwnerReference)
			o.podMeta["ownerReferences"] = append(refs, podperson.OwnerReference{APIVersion: "v1", Kind: "ConfigMap", Name: "extra", UID: "extra-uid"})
		}, true},
		// The controller writes the name hash on every Pod it makes, so it proves no adoption.
		{"the controller's name hash on the Pod", func(o managedFixtureObjects) { o.podLabels["agents.x-k8s.io/sandbox-name-hash"] = "abc123" }, false},
		{"a cold launch type on the Pod", func(o managedFixtureObjects) { o.podLabels["agents.x-k8s.io/launch-type"] = "cold" }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			persons := managedPersonalFixtureWith(t, "", "", "", "", row.edit)
			recipient, err := persons.ManagedRecipient(t.Context(), adaToken, adaPod())
			if !row.refused {
				if err != nil || recipient == nil || recipient.Owner != "ada@example.com" {
					t.Fatalf("managed login = %+v, %v; want the verified owner", recipient, err)
				}
				return
			}
			if !errors.Is(err, podperson.ErrManagedPodAdopted) || !errors.Is(err, podperson.ErrManagedPodUnverified) || recipient != nil {
				t.Fatalf("managed login = %+v, %v; want ErrManagedPodAdopted, which is ErrManagedPodUnverified", recipient, err)
			}
			if person, _, err := persons.ManagedForExchange(t.Context(), adaToken, adaPod(), "broker-exchange"); !errors.Is(err, podperson.ErrManagedPodAdopted) || person != "" {
				t.Fatalf("managed exchange = %q, %v; want ErrManagedPodAdopted", person, err)
			}
		})
	}
}

func TestManagedPersonalRecipientRefusesAWorkerWithoutProtection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(o managedFixtureObjects)
	}{
		{"no protection pins", func(o managedFixtureObjects) { o.settings.Protection = nil }},
		{"three protection pins", func(o managedFixtureObjects) { o.settings.Protection = o.settings.Protection[:3] }},
		{"no session label setting", func(o managedFixtureObjects) { o.settings.SessionLabel = "" }},
		{"a binding that only warns", func(o managedFixtureObjects) {
			o.replies["GET /apis/admissionregistration.k8s.io/v1/validatingadmissionpolicybindings/launch-binding"].(map[string]any)["spec"] =
				map[string]any{"policyName": "launch", "validationActions": []string{"Warn"}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			persons := managedPersonalFixtureWith(t, "", "", "", "", row.edit)
			recipient, err := persons.ManagedRecipient(t.Context(), adaToken, adaPod())
			if !errors.Is(err, podperson.ErrManagedPodUnprotected) || !errors.Is(err, podperson.ErrManagedPodUnverified) || recipient != nil {
				t.Fatalf("managed login = %+v, %v; want ErrManagedPodUnprotected, which is ErrManagedPodUnverified", recipient, err)
			}
		})
	}
}

func TestPersonOfPodForExchangeRefusesAProtectedPodWithoutARecipient(t *testing.T) {
	t.Parallel()
	cutover := time.Now().Add(-time.Hour)
	for _, regime := range []struct {
		name    string
		cutover *time.Time
		want    error
	}{
		{"with the legacy label path retired", nil, podperson.ErrLegacyOwnerLabelRetired},
		{"inside the legacy owner-label window", &cutover, podperson.ErrManagedPodUnverified},
	} {
		for _, row := range []struct {
			name string
			edit func(o managedFixtureObjects)
		}{
			{"a protected Pod name", func(managedFixtureObjects) {}},
			{"a protected Pod with a broken launch chain", func(o managedFixtureObjects) { delete(o.podNotes, "example.com/launcher") }},
			{"an Engineering mark on a protected Pod", func(o managedFixtureObjects) {
				o.podNotes["agent-session/launch-mode"] = podperson.EngineeringLoginService
			}},
		} {
			t.Run(regime.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				persons := managedPersonalFixtureWith(t, "", "", "", "", func(o managedFixtureObjects) {
					o.settings.LegacyOwnerLabelCutover = regime.cutover
					row.edit(o)
				})
				// The label path of the exchange never answers for a protected Pod, even one whose
				// owner label names a rostered person: only a verified Recipient does.
				person, assignment, err := persons.PersonOfPodForExchange(t.Context(), adaToken, adaPod())
				if !errors.Is(err, regime.want) || person != "" || assignment != (identity.SandboxAssignment{}) {
					t.Fatalf("label exchange = %q, %+v, %v; want %v and no person", person, assignment, err, regime.want)
				}
				if person, err := persons.PersonOfOrdinaryPod(t.Context(), adaToken, adaPod()); !errors.Is(err, regime.want) || person != "" {
					t.Fatalf("ordinary person = %q, %v; want %v", person, err, regime.want)
				}
			})
		}
	}
}

type managedFixtureDirectory struct{ *groupstest.Directory }

func (d managedFixtureDirectory) MemberIdentity(group, login string) (string, bool) {
	if listed, fresh := d.Membership(group, login); listed && fresh {
		return "12345", true
	}
	return "", false
}

func (d managedFixtureDirectory) VerifyMemberIdentity(_ context.Context, group, login, subject, workspaceID string) (bool, error) {
	id, fresh := d.MemberIdentity(group, login)
	return fresh && id == subject && id == workspaceID, nil
}

// managedFixtureObjects are the objects and settings the fixture's worker serves, which a test may
// change before the first read.
type managedFixtureObjects struct {
	podLabels, podNotes, boxLabels, boxNotes, templateLabels, templateNotes map[string]string
	podMeta, boxMeta                                                        map[string]any
	replies                                                                 map[string]any
	settings                                                                *podperson.ManagedSettings
}

func managedPersonalFixture(t *testing.T, podRecord, sandboxRecord, marker, value string) *podperson.Persons {
	t.Helper()
	return managedPersonalFixtureWith(t, podRecord, sandboxRecord, marker, value, nil)
}

func managedPersonalFixtureWith(t *testing.T, podRecord, sandboxRecord, marker, value string, edit func(managedFixtureObjects)) *podperson.Persons {
	t.Helper()
	const (
		namespace    = "engineering"
		ownerIssuer  = "https://accounts.example.com"
		namePrefix   = "test-"
		name         = namePrefix + "ada-16f8b7b420a040e1a72941cda63bfd44"
		classKey     = "example.com/class"
		ownerKey     = "example.com/owner"
		launcherKey  = "example.com/launcher"
		sessionLabel = "example.com/reservation"
		admissionAPI = "admissionregistration.k8s.io/v1"
	)
	template := func() (map[string]string, map[string]string) {
		return map[string]string{podperson.OwnerLabel: "ada", sessionLabel: managedTestReservation},
			map[string]string{classKey: "personal", ownerKey: "ada@example.com", launcherKey: "bob@example.com"}
	}
	podLabels, podNotes := template()
	boxLabels, boxNotes := template()
	templateLabels, templateNotes := template()
	if podRecord != "" {
		podNotes["agent-session/omp-session"] = podRecord
	}
	if sandboxRecord != "" {
		boxNotes[podperson.RecordedSessionAnnotation] = sandboxRecord
	}
	switch marker {
	case "kueue.x-k8s.io/multikueue-origin":
		boxLabels[marker] = value
	case "":
	default:
		boxNotes[marker] = value
	}
	metadata := func(uid string, labels, annotations map[string]string) map[string]any {
		return map[string]any{"name": name, "namespace": namespace, "uid": uid, "labels": labels, "annotations": annotations}
	}
	podMeta := metadata(adaPodUID, podLabels, podNotes)
	podMeta["ownerReferences"] = []podperson.OwnerReference{{
		APIVersion: podperson.SandboxAPIVersion, Kind: podperson.SandboxKind, Name: name, UID: managedTestSandboxUID, Controller: true,
	}}
	boxMeta := metadata(managedTestSandboxUID, boxLabels, boxNotes)
	replies := map[string]any{
		"GET /api/v1/namespaces/engineering/pods/" + name: map[string]any{
			"kind": "Pod", "metadata": podMeta, "status": map[string]string{"phase": "Pending"},
		},
		"GET /apis/" + podperson.SandboxAPIVersion + "/namespaces/engineering/sandboxes/" + name: map[string]any{
			"apiVersion": podperson.SandboxAPIVersion, "kind": podperson.SandboxKind, "metadata": boxMeta,
			"spec": map[string]any{"podTemplate": map[string]any{"metadata": map[string]any{"labels": templateLabels, "annotations": templateNotes}}},
		},
	}
	var protection []podperson.ProtectionPin
	for _, policy := range []string{"launch", "session", "stream", "service-proxy"} {
		binding := policy + "-binding"
		pin := func(name string) podperson.ResourcePin {
			return podperson.ResourcePin{Name: name, UID: name + "-uid", Generation: 1}
		}
		protection = append(protection, podperson.ProtectionPin{Policy: pin(policy), Binding: pin(binding)})
		replies["GET /apis/"+admissionAPI+"/validatingadmissionpolicies/"+policy] = map[string]any{
			"apiVersion": admissionAPI, "kind": "ValidatingAdmissionPolicy", "metadata": pin(policy),
			"spec": map[string]string{"failurePolicy": "Fail"},
		}
		replies["GET /apis/"+admissionAPI+"/validatingadmissionpolicybindings/"+binding] = map[string]any{
			"apiVersion": admissionAPI, "kind": "ValidatingAdmissionPolicyBinding", "metadata": pin(binding),
			"spec": map[string]any{"policyName": policy, "validationActions": []string{"Deny"}},
		}
	}
	worker := apiServer(t, func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		if key == "POST /apis/authentication.k8s.io/v1/tokenreviews" {
			var request struct {
				Spec struct {
					Token     string   `json:"token"`
					Audiences []string `json:"audiences"`
				} `json:"spec"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Spec.Token != adaToken || !slices.Contains(request.Spec.Audiences, "broker-exchange") {
				t.Error("the worker received an unexpected TokenReview")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"kind":"TokenReview","status":{"authenticated":true,"audiences":["broker-exchange"],
				"user":{"username":"` + session + `","extra":{"authentication.kubernetes.io/pod-name":["` + name + `"],
				"authentication.kubernetes.io/pod-uid":["` + adaPodUID + `"]}}}}`))
			return
		}
		if answer, ok := replies[key]; ok {
			_ = json.NewEncoder(w).Encode(answer)
			return
		}
		t.Errorf("the broker called an unexpected worker path %s", key)
		w.WriteHeader(http.StatusBadRequest)
	})
	rig := newRig()
	p := rig.persons
	p.Groups = managedFixtureDirectory{rig.groups}
	p.LiveVerifiedSubject = func(_ context.Context, login, issuer string) (string, error) {
		if login == "ada@example.com" && issuer == ownerIssuer {
			return "12345", nil
		}
		return "", nil
	}
	p.SubjectReplaced = func(context.Context, string, string, string) (bool, error) { return false, nil }
	settings := podperson.ManagedSettings{
		Namespaces: []string{namespace}, Audience: "broker-exchange", NamePrefix: namePrefix,
		ClassAnnotation: classKey, ClassValue: "personal", OwnerAnnotation: ownerKey, OwnerIssuer: ownerIssuer,
		LauncherAnnotation: launcherKey, SessionLabel: sessionLabel, Protection: protection, ManagerNamespaces: []string{namespace},
	}
	if edit != nil {
		edit(managedFixtureObjects{
			podLabels: podLabels, podNotes: podNotes, boxLabels: boxLabels, boxNotes: boxNotes,
			templateLabels: templateLabels, templateNotes: templateNotes,
			podMeta: podMeta, boxMeta: boxMeta, replies: replies, settings: &settings,
		})
	}
	p.Workers = map[string]podperson.ManagedWorker{cluster: {Worker: worker, Manager: worker, Settings: settings}}
	return p
}
