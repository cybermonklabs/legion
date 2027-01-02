package actorrequests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	authn "k8s.io/api/authentication/v1"
	authz "k8s.io/api/authorization/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	devBox        = "dev-box@theorem-agent-infra.iam.gserviceaccount.com"
	stranger      = "builder@theorem-agent-infra.iam.gserviceaccount.com"
	suspender     = "suspender@theorem-agent-infra.iam.gserviceaccount.com"
	infraAtespace = "legion-infra"
	betAtespace   = "legion-bet"
	issueActor    = "8d4f6f1e-2b7a-4c1e-9f3a-5a6b7c8d9e01"
	otherActor    = "0b1c2d3e-4f50-4a6b-8c7d-9e0f1a2b3c4d"
)

// reviewLog is the SubjectAccessReview stub: it answers from a fixed table, allowed for dev-box's
// operate, suspend and rescue in INFRA's atespace, for the suspender's suspend there and not its
// operate, and refused for every other review, and it keeps each review it answered in order, with
// the actor calls between them. The table names the namespace, the group, the resources and the
// verbs as the cluster's RBAC does, as literals, so a route whose reviews name others is refused.
type reviewLog struct {
	mu     sync.Mutex
	events []string
	sars   []authz.SubjectAccessReviewSpec
}

func (l *reviewLog) note(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *reviewLog) allow(spec authz.SubjectAccessReviewSpec) bool {
	l.mu.Lock()
	l.sars = append(l.sars, spec)
	l.mu.Unlock()
	a := spec.ResourceAttributes
	if a == nil || a.Namespace != "agent-session-control" || a.Group != "actors.authorization.theorem.dev" || a.Name != infraAtespace {
		return false
	}
	switch spec.User {
	case devBox:
		return a.Resource == "operators" && a.Verb == "operate" ||
			a.Resource == "sessions" && (a.Verb == "suspend" || a.Verb == "rescue")
	case suspender:
		return a.Resource == "sessions" && a.Verb == "suspend"
	}
	return false
}

func (l *reviewLog) take() ([]string, []authz.SubjectAccessReviewSpec) {
	l.mu.Lock()
	defer l.mu.Unlock()
	events, sars := l.events, l.sars
	l.events, l.sars = nil, nil
	return events, sars
}

func kubeStub(log *reviewLog) *fake.Clientset {
	kube := fake.NewClientset()
	kube.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authn.TokenReview).DeepCopy()
		switch review.Spec.Token {
		case "dev-box-token":
			review.Status = authn.TokenReviewStatus{Authenticated: true, User: authn.UserInfo{Username: devBox, Groups: []string{"system:authenticated"}}}
		case "stranger-token":
			review.Status = authn.TokenReviewStatus{Authenticated: true, User: authn.UserInfo{Username: stranger, Groups: []string{"system:authenticated"}}}
		case "suspender-token":
			review.Status = authn.TokenReviewStatus{Authenticated: true, User: authn.UserInfo{Username: suspender, Groups: []string{"system:authenticated"}}}
		default:
			review.Status = authn.TokenReviewStatus{Authenticated: false, Error: "unknown token"}
		}
		return true, review, nil
	})
	kube.PrependReactor("create", "subjectaccessreviews", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authz.SubjectAccessReview).DeepCopy()
		allowed := log.allow(review.Spec)
		name := ""
		if review.Spec.ResourceAttributes != nil {
			name = review.Spec.ResourceAttributes.Verb + " on " + review.Spec.ResourceAttributes.Resource + " named " + review.Spec.ResourceAttributes.Name
		}
		log.note("review " + name)
		review.Status = authz.SubjectAccessReviewStatus{Allowed: allowed}
		return true, review, nil
	})
	return kube
}

// daemonActors is the daemon's one issue actor in INFRA's atespace.
type daemonActors struct {
	log    *reviewLog
	mu     sync.Mutex
	served []Op
}

func (d *daemonActors) Owned(_ context.Context, atespace, uid string) error {
	d.log.note("owned " + atespace + "/" + uid)
	if atespace == infraAtespace && uid == issueActor {
		return nil
	}
	return fmt.Errorf("actor %s/%s: %w", atespace, uid, ErrNotOwned)
}

func (d *daemonActors) Serve(_ context.Context, op Op, atespace, uid string, _ json.RawMessage) (any, error) {
	d.log.note("serve " + string(op))
	d.mu.Lock()
	d.served = append(d.served, op)
	d.mu.Unlock()
	if op == OpRescue {
		return StreamResult(func(w io.Writer) error {
			_, err := io.WriteString(w, "archive of "+uid)
			return err
		}), nil
	}
	return map[string]string{"op": string(op), "actor": atespace + "/" + uid}, nil
}

func (d *daemonActors) take() []Op {
	d.mu.Lock()
	defer d.mu.Unlock()
	served := d.served
	d.served = nil
	return served
}

func post(t *testing.T, server *httptest.Server, token string, req Request) (int, string, http.Header) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequest(http.MethodPost, server.URL+Path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(data), response.Trailer
}

// v-actor-operators-daemon, its unit part: the daemon's operator route, with a SubjectAccessReview
// stub that answers from a fixed table (allowed for dev-box@theorem-agent-infra's operate, suspend
// and rescue in INFRA's atespace, refused for every other review). Each request that the route
// serves, of suspend, resume, reach-resume, rescue, move and return, makes its two reviews with the
// actor's atespace before the daemon looks the actor up, and no request is served without them.
// dev-box's suspend and rescue of an issue actor that the daemon owns in INFRA's atespace are each
// admitted, with its operate review allowed; its resume, reach-resume, move and return of that
// actor are each refused, and so is every request of an account the table does not allow, of an
// actor in another atespace and of an actor the daemon does not own.
//
// Controls: a route that serves one request without its reviews fails on the served request with no
// reviews; reviews that name no atespace are refused by the table, so dev-box's suspend is refused.
func TestTheOperatorRouteAdmitsEachRequestByItsReviewsOfTheActorsAtespace(t *testing.T) {
	t.Parallel()
	log := &reviewLog{}
	kube := kubeStub(log)
	actors := &daemonActors{log: log}
	handler, err := Handler(KubernetesCaller(kube.AuthenticationV1().TokenReviews(), kube.AuthorizationV1().SubjectAccessReviews()), actors, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	for _, c := range []struct {
		name     string
		token    string
		op       Op
		atespace string
		uid      string
		status   int
		reviews  bool // whether the two reviews are made for this request
		owned    bool // whether the daemon looks the actor up, after the reviews
	}{
		{"dev-box suspends INFRA's issue actor", "dev-box-token", OpSuspend, infraAtespace, issueActor, http.StatusOK, true, true},
		{"dev-box rescues INFRA's issue actor", "dev-box-token", OpRescue, infraAtespace, issueActor, http.StatusOK, true, true},
		{"dev-box resumes INFRA's issue actor", "dev-box-token", OpResume, infraAtespace, issueActor, http.StatusForbidden, true, false},
		{"dev-box reach-resumes INFRA's issue actor", "dev-box-token", OpReachResume, infraAtespace, issueActor, http.StatusForbidden, true, false},
		{"dev-box moves INFRA's issue actor", "dev-box-token", OpMove, infraAtespace, issueActor, http.StatusForbidden, true, false},
		{"dev-box returns INFRA's issue actor", "dev-box-token", OpReturn, infraAtespace, issueActor, http.StatusForbidden, true, false},
		{"an account the table does not allow suspends INFRA's issue actor", "stranger-token", OpSuspend, infraAtespace, issueActor, http.StatusForbidden, true, false},
		{"an account the table does not allow rescues INFRA's issue actor", "stranger-token", OpRescue, infraAtespace, issueActor, http.StatusForbidden, true, false},
		{"an account allowed to suspend and not to operate suspends INFRA's issue actor", "suspender-token", OpSuspend, infraAtespace, issueActor, http.StatusForbidden, true, false},
		{"dev-box suspends an actor in BET's atespace", "dev-box-token", OpSuspend, betAtespace, issueActor, http.StatusForbidden, true, false},
		{"dev-box suspends an actor in INFRA's atespace that the daemon does not own", "dev-box-token", OpSuspend, infraAtespace, otherActor, http.StatusForbidden, true, true},
		{"a token the TokenReview does not authenticate", "forged-token", OpSuspend, infraAtespace, issueActor, http.StatusForbidden, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body, trailer := post(t, server, c.token, Request{Op: c.op, Atespace: c.atespace, ActorUID: c.uid})
			events, sars := log.take()
			served := actors.take()
			if status != c.status {
				t.Errorf("%s %s/%s = HTTP %d (%s), want %d", c.op, c.atespace, c.uid, status, strings.TrimSpace(body), c.status)
			}
			wantServed := c.status == http.StatusOK
			if got := slices.Contains(served, c.op); got != wantServed {
				t.Errorf("%s served %t, want %t (events %q)", c.op, got, wantServed, events)
			}
			if wantServed && c.op == OpRescue && (body != "archive of "+issueActor || trailer.Get(ResultTrailer) != "complete") {
				t.Errorf("rescue answered %q with trailer %q, want the archive and a complete trailer", body, trailer.Get(ResultTrailer))
			}
			if !c.reviews {
				if len(sars) != 0 {
					t.Errorf("%s with an unauthenticated token made reviews %+v, want none", c.op, sars)
				}
				return
			}
			var verbs []string
			for _, sar := range sars {
				a := sar.ResourceAttributes
				if a == nil || a.Name != c.atespace || a.Namespace != ControlNamespace || a.Group != Group {
					t.Errorf("%s made the review %+v, want one in %s of group %s named %s", c.op, a, ControlNamespace, Group, c.atespace)
					continue
				}
				verbs = append(verbs, a.Verb+" on "+a.Resource)
			}
			if want := []string{string(c.op) + " on " + SessionsResource, OperateVerb + " on " + OperatorsResource}; !slices.Equal(verbs, want) {
				t.Errorf("%s made the reviews %q, want %q", c.op, verbs, want)
			}
			owned := slices.IndexFunc(events, func(e string) bool { return strings.HasPrefix(e, "owned ") })
			if (owned >= 0) != c.owned {
				t.Errorf("%s looked the actor up %t, want %t (events %q)", c.op, owned >= 0, c.owned, events)
			}
			if owned >= 0 && owned < 2 {
				t.Errorf("%s looked the actor up before its two reviews: events %q", c.op, events)
			}
			if serve := slices.IndexFunc(events, func(e string) bool { return strings.HasPrefix(e, "serve ") }); serve >= 0 && serve < 2 {
				t.Errorf("%s was served before its two reviews: events %q", c.op, events)
			}
		})
	}

	// Every served request made its reviews: the served ops above are checked one by one; here the
	// table's grants are read back, so a table that admits more fails too.
	for _, op := range Ops {
		request, operator := Reviews(op, infraAtespace)
		want := op == OpSuspend || op == OpRescue
		if got := log.allow(authz.SubjectAccessReviewSpec{User: devBox, ResourceAttributes: &request}); got != want {
			t.Errorf("the stub table answers dev-box's %s review %t, want %t", op, got, want)
		}
		if !log.allow(authz.SubjectAccessReviewSpec{User: devBox, ResourceAttributes: &operator}) {
			t.Errorf("the stub table refuses dev-box's operate review for %s", op)
		}
	}
}

// A request whose form is wrong is refused before any review: a session-named request (a Legion
// actor has no session), an actor UID that is not a UUID, an atespace that is not a DNS label, and
// an op the route does not serve.
func TestTheOperatorRouteRefusesAMalformedRequestBeforeAnyReview(t *testing.T) {
	t.Parallel()
	log := &reviewLog{}
	kube := kubeStub(log)
	actors := &daemonActors{log: log}
	handler, err := Handler(KubernetesCaller(kube.AuthenticationV1().TokenReviews(), kube.AuthorizationV1().SubjectAccessReviews()), actors, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	for _, c := range []struct{ name, body string }{
		{"a session-named request", `{"op":"suspend","session_id":"` + issueActor + `"}`},
		{"an actor UID that is no UUID", `{"op":"suspend","atespace":"legion-infra","actor_uid":"not-a-uuid"}`},
		{"an atespace that is no DNS label", `{"op":"suspend","atespace":"Legion_INFRA","actor_uid":"` + issueActor + `"}`},
		{"an op the route does not serve", `{"op":"delete","atespace":"legion-infra","actor_uid":"` + issueActor + `"}`},
		{"two documents", `{"op":"suspend","atespace":"legion-infra","actor_uid":"` + issueActor + `"}{}`},
	} {
		r, err := http.NewRequest(http.MethodPost, server.URL+Path, strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer dev-box-token")
		response, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		events, sars := log.take()
		if response.StatusCode != http.StatusBadRequest || len(sars) != 0 || len(actors.take()) != 0 {
			t.Errorf("%s = HTTP %d, reviews %d, events %q; want 400 with no review and nothing served", c.name, response.StatusCode, len(sars), events)
		}
	}
	response, err := server.Client().Post(server.URL+Path, "application/json", strings.NewReader(`{"op":"suspend","atespace":"legion-infra","actor_uid":"`+issueActor+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Errorf("a request with no bearer = HTTP %d, want 401", response.StatusCode)
	}
}

// An admitted op's refusal is answered 409 and its bad request 400; a streamed result that fails
// before it writes is answered as JSON with no complete trailer.
func TestTheOperatorRouteAnswersAnOpsErrorByItsKind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		err    error
		result any
		status int
	}{
		{"a refusal", fmt.Errorf("a Legion actor has no session to move: %w", ErrRefused), nil, http.StatusConflict},
		{"a bad body", fmt.Errorf("a suspend takes no body: %w", ErrBadRequest), nil, http.StatusBadRequest},
		{"a failure", errors.New("Agent Substrate did not answer"), nil, http.StatusInternalServerError},
		{"a stream that fails before it writes", nil, StreamResult(func(io.Writer) error { return fmt.Errorf("the actor runs: %w", ErrRefused) }), http.StatusConflict},
	} {
		recorder := httptest.NewRecorder()
		finish(recorder, Request{Op: OpRescue}, c.result, c.err, slog.Default())
		if recorder.Code != c.status || recorder.Header().Get(ResultTrailer) == "complete" {
			t.Errorf("%s = HTTP %d (trailer %q), want %d with no complete trailer", c.name, recorder.Code, recorder.Header().Get(ResultTrailer), c.status)
		}
	}
}
