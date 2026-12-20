package podperson_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/podperson/podpersontest"
)

// brokerBearer is the token the broker's reader account holds, which the stand-in API server
// requires; no credential.
const brokerBearer = "broker-" + "reader-token"

// apiServer is a stand-in Kubernetes API server: the TokenReview create and the pod get, answered
// as the API server answers them, each refused 401 without brokerBearer.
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

// TestReviewTokenCreatesATokenReview: the review is a create of authentication.k8s.io/v1
// TokenReview carrying the token and the audiences, and its answer is read for whether the token
// authenticated, the account it names and the pod its extra names.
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
			"audiences":["agent-secrets"]}}`))
	})
	review, err := server.ReviewToken(t.Context(), adaToken, []string{"agent-secrets", "broker-exchange"})
	if err != nil {
		t.Fatalf("ReviewToken: %v", err)
	}
	if want := (podperson.Review{Authenticated: true, Username: session, PodName: adaPodName, PodUID: adaPodUID}); review != want {
		t.Errorf("ReviewToken = %+v, want %+v", review, want)
	}
	if sent.APIVersion != "authentication.k8s.io/v1" || sent.Kind != "TokenReview" || sent.Spec.Token != adaToken ||
		strings.Join(sent.Spec.Audiences, ",") != "agent-secrets,broker-exchange" {
		t.Errorf("the review sent %+v, want a TokenReview of the token and both audiences", sent)
	}
}

// TestReviewTokenReadsAnUnauthenticatedToken: a token the API server no longer accepts, as for a
// deleted pod, is a review that did not authenticate, not an error.
func TestReviewTokenReadsAnUnauthenticatedToken(t *testing.T) {
	server := apiServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"kind":"TokenReview","status":{"authenticated":false,"error":"pod \"ada-agent-0\" not found"}}`))
	})
	review, err := server.ReviewToken(t.Context(), adaToken, []string{"agent-secrets"})
	if err != nil || review.Authenticated {
		t.Fatalf("ReviewToken(a deleted pod's token) = %+v, %v; want not authenticated and no error", review, err)
	}
}

// TestReviewTokenNeedsAnAudienceItSent: a review that authenticated is read as one only where its
// status.audiences holds an audience the review sent, since that is what shows the API server
// checked the token against those audiences. A review answering another audience, an empty list
// or no status.audiences at all is not authenticated, and is no error; one answering any audience
// sent is.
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

// TestReviewTokenAuthenticatesAtTheStandIn: the stand-in cluster's API server (podpersontest's
// Serve), which a broker process under test reads, answers a review of a token it accepts as the
// API server does, with an audience the review sent, so the review authenticates.
func TestReviewTokenAuthenticatesAtTheStandIn(t *testing.T) {
	cluster := podpersontest.New()
	cluster.AddPod(adaToken, session, "engineering", adaPodName, adaPodUID, podpersontest.Owned("ada"), "agent-secrets")
	server := &podperson.APIServer{URL: cluster.Serve(t, brokerBearer), HTTP: http.DefaultClient, Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: brokerBearer})}
	review, err := server.ReviewToken(t.Context(), adaToken, []string{"agent-secrets", "broker-exchange"})
	if want := (podperson.Review{Authenticated: true, Username: session, PodName: adaPodName, PodUID: adaPodUID}); err != nil || review != want {
		t.Fatalf("ReviewToken(at the stand-in) = %+v, %v; want %+v", review, err, want)
	}
}

// TestPodReadsTheNamedPod: the read is a get of the named pod, answering its UID and labels, and a
// pod the API server does not hold is ErrPodNotFound.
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

// TestTheAPIServersRefusalsAreUnavailable: a refusal of the broker's account, a server error, a
// redirect and an answer that is no object are ErrClusterUnavailable, naming the call, and the
// client follows no redirect, which would carry the broker's token elsewhere.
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
