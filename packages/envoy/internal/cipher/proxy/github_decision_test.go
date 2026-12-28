package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// askedDecider keeps every request the proxy asked it to decide, as the binder and the request
// reader made it, and answers through answer, or allows at revision 7 where that is nil.
type askedDecider struct {
	mu     sync.Mutex
	asked  []ghrequest.Request
	answer func(req ghrequest.Request) (ghrequest.Outcome, error)
}

func (d *askedDecider) DecideGitHubRequest(_ context.Context, _ requests.AirlockConnection, _ string, req ghrequest.Request) (ghrequest.Outcome, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, req)
	if d.answer == nil {
		return ghrequest.Outcome{Allowed: true, Policies: []string{"team/allow"}, Revision: 7}, nil
	}
	return d.answer(req)
}

func (d *askedDecider) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.asked)
}

// last is the request asked about last, and only the one request asked about.
func (d *askedDecider) last(t *testing.T) ghrequest.Request {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.asked) == 0 {
		t.Fatal("the proxy asked for no decision")
	}
	return d.asked[len(d.asked)-1]
}

func (d *askedDecider) only(t *testing.T) ghrequest.Request {
	t.Helper()
	if n := d.count(); n != 1 {
		t.Fatalf("the proxy asked for %d decisions; want one", n)
	}
	return d.last(t)
}

// newDecidedRig is a routed rig over acme and beta whose proxy asks a recording decider.
func newDecidedRig(t *testing.T, answer func(ghrequest.Request) (ghrequest.Outcome, error)) (*routedRig, *askedDecider) {
	t.Helper()
	fake := newFakeGrants()
	rr := newRoutedRigWith(t, fake, Options{Grants: newSubscriptionGrants(fake)}, routedStand(), appGrant(routedApp, "acme", "beta"))
	asked := &askedDecider{answer: answer}
	rr.proxy.decider = asked
	return rr, asked
}

// sorted is repositories in order, since the binder answers them as it read them.
func sorted(repositories []string) []string { return slices.Sorted(slices.Values(repositories)) }

// TestGraphQLRepositoriesOfWholeDocument: the decision is asked about every repository the binder
// recognized in the request, each once: those of the operation GitHub does not run, and one named
// by a variable. The two controls are the readers this replaces, on the same document: one of the
// run operation alone, and one that keeps the first name. Each must miss a repository.
func TestGraphQLRepositoriesOfWholeDocument(t *testing.T) {
	const run = `query Run { repository(owner: "acme", name: "widgets") { id } }`
	const document = run + ` query Other($name: String!) { repository(owner: "acme", name: $name) { id } }`
	want := []string{"acme/gadgets", "acme/widgets"}
	body := graphQL(document, `{"name":"gadgets"}`)
	body = body[:len(body)-1] + `,"operationName":"Run"}`

	rr, asked := newDecidedRig(t, nil)
	rr.call(http.MethodPost, "/graphql", body, rr.holder(routedApp, "acme"), "Cipher-Repository", "Acme/Widgets")
	if got := sorted(asked.only(t).Repositories); !slices.Equal(got, want) {
		t.Fatalf("the decision was asked about %v; want %v", got, want)
	}

	whole := parseGitHubGraphQL([]byte(body))
	alone := parseGitHubGraphQL([]byte(graphQL(run, `{}`)))
	for control, names := range map[string][]githubName{
		"a reader of the run operation alone": graphQLNames(graphQLCall{githubGraphQL: alone}),
		"a reader that keeps the first name":  graphQLNames(graphQLCall{githubGraphQL: whole})[:1],
	} {
		if got := sorted(namedRepositories(names)); slices.Equal(got, want) || len(got) != 1 {
			t.Errorf("%s reads %v; the control must miss a repository, or this test cannot fail", control, got)
		}
	}
}

// TestARepositoryNamedTwiceIsAskedOnce: the header names a repository and the path names it by its
// id, which the binder resolves to the same full name, and the decision is asked about it once.
func TestARepositoryNamedTwiceIsAskedOnce(t *testing.T) {
	rr, asked := newDecidedRig(t, nil)
	rr.call(http.MethodGet, "/repositories/101/pulls", "", rr.holder(routedApp, "acme"), "Cipher-Repository", "Acme/A")
	if len(rr.logs.ownerLookups()) == 0 {
		t.Fatal("the binder resolved no repository id; the test rests on the path naming one")
	}
	if got := asked.only(t).Repositories; !slices.Equal(got, []string{"acme/a"}) {
		t.Fatalf("the decision was asked about %v; want acme/a once", got)
	}
}

// TestEventSubscriptionRepository: a create is decided on the repository its resource_url names,
// and a later call by the subscription's id on the repository the broker recorded, which nothing
// in that call names. A Cipher-Repository header naming another is refused by the binder, as
// before, and reaches no decision.
func TestEventSubscriptionRepository(t *testing.T) {
	rr, asked := newDecidedRig(t, nil)
	held := rr.holder(routedApp, "acme")
	answer, body := rr.call(http.MethodPost, "/event-subscriptions", subscribe("https://github.com/beta/b/pull/4"), held)
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("the create answered %d %q; want 201", answer.StatusCode, body)
	}
	if got := asked.only(t).Repositories; !slices.Equal(got, []string{"beta/b"}) {
		t.Fatalf("the create was decided on %v; want beta/b", got)
	}
	path := "/event-subscriptions/" + subscriptionID(t, rr.standCalls(0)[0])
	if answer, body = rr.call(http.MethodGet, path, "", held); answer.StatusCode != http.StatusOK {
		t.Fatalf("the read by id answered %d %q; want 200", answer.StatusCode, body)
	}
	if got := asked.last(t).Repositories; asked.count() != 2 || !slices.Equal(got, []string{"beta/b"}) {
		t.Fatalf("after %d decisions the read by id was decided on %v; want the recorded beta/b", asked.count(), got)
	}
	answer, body = rr.call(http.MethodGet, path, "", held, "Cipher-Repository", "acme/a")
	checkRefused(t, rr.rig, "a read by id with another repository's header", answer, body, http.StatusForbidden, refusedNotServed)
	if asked.count() != 2 {
		t.Fatalf("the refused read asked for a decision: %+v", asked.last(t))
	}
}

// TestARefusedRequestSendsNothingAndKeepsTheGrant: a refusal is 403 with its JSON body and its
// fields on the refusal line, nothing of the request reaches GitHub, and the same grant carries
// an allowed request before it and after it.
func TestARefusedRequestSendsNothingAndKeepsTheGrant(t *testing.T) {
	rr, _ := newDecidedRig(t, func(req ghrequest.Request) (ghrequest.Outcome, error) {
		if req.Path == "/repos/acme/a/commits" {
			return ghrequest.Outcome{Revision: 7, Refusal: &ghrequest.Refusal{
				Reason: "forbid", Policies: []string{"team/no-commits"}, Repositories: req.Repositories, Revision: 7,
			}}, nil
		}
		return ghrequest.Outcome{Allowed: true, Policies: []string{"team/allow"}, Revision: 7}, nil
	})
	held := rr.holder(routedApp, "acme")
	allowed := func(when string) {
		t.Helper()
		sent := len(rr.standCalls(0))
		if answer, body := rr.call(http.MethodGet, "/repos/acme/a", "", held); answer.StatusCode != http.StatusOK {
			t.Fatalf("the allowed read %s the refusal answered %d %q; want 200", when, answer.StatusCode, body)
		}
		if calls := rr.standCalls(sent); len(calls) != 1 || !calls[0].Minted {
			t.Fatalf("the allowed read %s the refusal reached GitHub as %+v; want one call with a minted token", when, calls)
		}
	}
	allowed("before")
	sent := len(rr.standCalls(0))
	answer, body := rr.call(http.MethodGet, "/repos/acme/a/commits", "", held)
	if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeGitHubRequestNotAllowed {
		t.Fatalf("the refused read answered %d %q with code %q; want 403 %s", answer.StatusCode, body, answer.Header.Get(codeHeader), codeGitHubRequestNotAllowed)
	}
	var refusal ghrequest.Refusal
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		t.Fatalf("the refusal's body %q is no JSON: %v", body, err)
	}
	if refusal.Code != codeGitHubRequestNotAllowed || refusal.Reason != "forbid" || refusal.Revision != 7 ||
		!slices.Equal(refusal.Policies, []string{"team/no-commits"}) || !slices.Equal(refusal.Repositories, []string{"acme/a"}) {
		t.Fatalf("the refusal = %+v; want the forbid on acme/a at revision 7", refusal)
	}
	if calls := rr.standCalls(sent); len(calls) != 0 {
		t.Fatalf("the refused read reached GitHub as %+v", calls)
	}
	refusals := rr.logs.refusals()
	if len(refusals) != 1 || refusals[0].fields["decision_reason"] != "forbid" || refusals[0].fields["decision_revision"] != int64(7) {
		t.Fatalf("the refusal lines = %v; want one naming the forbid at revision 7", refusals)
	}
	allowed("after")
}

// TestACedarFailureIsNamedOnItsLineAlone: where Cedar could not be asked, the refusal line says why
// and the caller's answer does not. The control is a refusal Cedar decided, whose line has no such
// field.
func TestACedarFailureIsNamedOnItsLineAlone(t *testing.T) {
	const why = "the schema rejects the context"
	rr, _ := newDecidedRig(t, func(req ghrequest.Request) (ghrequest.Outcome, error) {
		out := ghrequest.Outcome{Revision: 7, Refusal: &ghrequest.Refusal{Reason: "none", Repositories: req.Repositories, Revision: 7}}
		if req.Path == "/repos/acme/a/commits" {
			out.Refusal.Reason, out.Err = "error", errors.New(why)
		}
		return out, nil
	})
	held := rr.holder(routedApp, "acme")
	answer, body := rr.call(http.MethodGet, "/repos/acme/a/commits", "", held)
	if answer.StatusCode != http.StatusForbidden || !strings.Contains(body, `"reason":"error"`) {
		t.Fatalf("the read Cedar failed on answered %d %q; want 403 with the reason error", answer.StatusCode, body)
	}
	if strings.Contains(body, why) || strings.Contains(fmt.Sprint(answer.Header), why) {
		t.Errorf("the caller was answered %v %q, which says why Cedar failed", answer.Header, body)
	}
	rr.call(http.MethodGet, "/repos/acme/a", "", held)
	refusals := rr.logs.refusals()
	if len(refusals) != 2 || refusals[0].fields["decision_error"] != why {
		t.Fatalf("the refusal lines = %v; want two, the first saying %q", refusals, why)
	}
	if value, named := refusals[1].fields["decision_error"]; named {
		t.Errorf("the line of a refusal Cedar decided names decision_error=%v; want none", value)
	}
}

// TestOnlyADecidedRequestLogsItsDecision: a name Cedar does not decide is allowed at no revision,
// and its call line names no decision, where a decided request's names its revision. The two run
// through one proxy, so a line that never carries the fields fails too.
func TestOnlyADecidedRequestLogsItsDecision(t *testing.T) {
	rr, asked := newDecidedRig(t, func(req ghrequest.Request) (ghrequest.Outcome, error) {
		if strings.HasSuffix(req.Path, "/commits") {
			return ghrequest.Outcome{Allowed: true, Policies: []string{"team/allow"}, Revision: 7}, nil
		}
		return ghrequest.Outcome{Allowed: true}, nil
	})
	held := rr.holder(routedApp, "acme")
	rr.call(http.MethodGet, "/repos/acme/a", "", held)
	rr.call(http.MethodGet, "/repos/acme/a/commits", "", held)
	if asked.last(t).GraphQL != nil {
		t.Errorf("a REST read was decided with the GraphQL operation %+v; want none", asked.last(t).GraphQL)
	}
	undecided := callLineOf(t, rr.rig, map[string]any{"path": "/repos/acme/a"})
	decided := callLineOf(t, rr.rig, map[string]any{"path": "/repos/acme/a/commits"})
	for _, field := range []string{"decision_reason", "decision_policies", "decision_revision"} {
		if value, named := undecided.fields[field]; named {
			t.Errorf("the undecided request's line names %s=%v; want no decision", field, value)
		}
		if _, named := decided.fields[field]; !named {
			t.Errorf("the decided request's line names no %s", field)
		}
	}
	if got := decided.fields["decision_revision"]; got != int64(7) {
		t.Errorf("the decided request's line names revision %v; want 7", got)
	}
}

// TestADecisionThatCannotBeMadeIsUnavailable: a decider's error is the proxy's 503 for a read that
// did not happen, with none of the error's words, and nothing reaches GitHub. The first and the
// last request, which the decider answers, are served by the same grant.
func TestADecisionThatCannotBeMadeIsUnavailable(t *testing.T) {
	for _, row := range []struct {
		err  error
		code string
	}{
		{errors.New("no policy at revision 9 decides the-secret-word"), "GRANT_UNREADABLE"},
		{fmt.Errorf("catch up: %w", policy.ErrPolicyStale), "POLICY_STALE"},
	} {
		t.Run(row.code, func(t *testing.T) {
			var failing atomic.Bool
			rr, _ := newDecidedRig(t, func(ghrequest.Request) (ghrequest.Outcome, error) {
				if failing.Load() {
					return ghrequest.Outcome{}, row.err
				}
				return ghrequest.Outcome{Allowed: true, Revision: 7}, nil
			})
			held := rr.holder(routedApp, "acme")
			read := func() (*http.Response, string, int) {
				sent := len(rr.standCalls(0))
				answer, body := rr.call(http.MethodGet, "/repos/acme/a", "", held)
				return answer, body, len(rr.standCalls(sent))
			}
			for step, fails := range []bool{false, true, false} {
				failing.Store(fails)
				answer, body, reached := read()
				if !fails {
					if answer.StatusCode != http.StatusOK || reached != 1 {
						t.Fatalf("read %d answered %d %q and reached GitHub %d times; want 200 and once", step, answer.StatusCode, body, reached)
					}
					continue
				}
				if answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != row.code || reached != 0 {
					t.Fatalf("the undecidable read answered %d %s %q and reached GitHub %d times; want 503 %s and none", answer.StatusCode, answer.Header.Get(codeHeader), body, reached, row.code)
				}
				if strings.Contains(body, "the-secret-word") {
					t.Fatalf("the answer %q carries the read's own words", body)
				}
			}
		})
	}
}

// tokenValueGrant makes the rig's one name a bare-token GitHub profile: its token in the value
// slot, with the installation its release named under that slot, which is the shape
// requests.metadataSplit leaves for a profile whose github.value is token. An installation of 0
// names none, which is a release that recorded no installation.
func tokenValueGrant(r *rig, installation int64) {
	conn := testConnection()
	conn.Names = map[string]requests.AirlockGrantName{workerName: {Type: "github-app", Slots: map[string]string{requests.SlotValue: workerPlaceholder}}}
	r.grants.setConnection(workerPlaceholder, conn)
	value := requests.AirlockSecret{
		Slots: map[string]string{requests.SlotValue: githubAcmeToken}, Type: "github-app", GitHubValue: githubname.ValueToken,
	}
	if installation != 0 {
		value.Installations = map[string]secrets.Installation{requests.SlotValue: {Account: "acme", ID: installation}}
	}
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{workerName: value})
}

// appValueGrant makes it the App's own JSON Web Token: the same value slot, naming no
// installation, which is bound to none.
func appValueGrant(r *rig) {
	conn := testConnection()
	conn.Names = map[string]requests.AirlockGrantName{workerName: {Type: "github-app", Slots: map[string]string{requests.SlotValue: workerPlaceholder}}}
	r.grants.setConnection(workerPlaceholder, conn)
	r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{workerName: {
		Slots: map[string]string{requests.SlotValue: githubAcmeToken}, Type: "github-app", GitHubValue: githubname.ValueApp,
	}})
}

// TestWhichReleaseFormsAreDecided records which GitHub release forms the proxy decides, and
// holds the three apart.
//
//   - An installations profile is bound to an installation by this request, under a
//     github:<account> slot, and is decided.
//   - A profile whose github.value is token carries one installation's token in the value slot,
//     fixed when its grant was released rather than by this request, and is decided by its grant
//     alone. Nothing here asks Cedar about it, and its request is carried as before the
//     conversion.
//   - The App's own JSON Web Token is the value slot naming no installation, is bound to none,
//     and is carried under /app as before the conversion.
//
// Each row reads the stand as well as the status, so a form that was quietly stopped from
// reaching GitHub fails here rather than reading as a pass.
func TestWhichReleaseFormsAreDecided(t *testing.T) {
	for _, form := range []struct {
		name    string
		path    string
		hold    func(*rig)
		decided bool
	}{
		{"an installations profile, bound by this request", "/repos/acme/a", func(r *rig) { r.useGitHubAppGrant() }, true},
		{"a bare-token profile, bound when its grant was released", "/repos/acme/a", func(r *rig) { tokenValueGrant(r, 7001) }, false},
		{"the App's own JSON Web Token, bound to no installation", "/app", appValueGrant, false},
	} {
		t.Run(form.name, func(t *testing.T) {
			r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
			asked := &askedDecider{}
			r.proxy.decider = asked
			form.hold(r)
			sent := len(r.service.Requests())
			answer, body := r.do(r.client(workerPlaceholder), http.MethodGet, "https://"+boundHost+form.path, "",
				"Authorization", "Bearer "+workerPlaceholder)
			reached := len(r.service.Requests()) - sent
			if answer.StatusCode == http.StatusForbidden || reached != 1 {
				t.Fatalf("the read answered %d %q and reached the service %d times; want it carried once, as before the conversion", answer.StatusCode, body, reached)
			}
			if want := map[bool]int{true: 1, false: 0}[form.decided]; asked.count() != want {
				t.Fatalf("%s asked for %d decisions; want %d", form.name, asked.count(), want)
			}
			if form.decided {
				if got := asked.only(t).Repositories; !slices.Equal(got, []string{"acme/a"}) {
					t.Fatalf("the decision was asked about %v; want the repository the path names", got)
				}
			}
		})
	}
}

// TestABareTokenKeepsItsGrantsScope records the rest of a bare-token release's behaviour, which
// its grant alone decides: the token of the installation its release named goes into the request,
// the proxy's own checks still answer, and no decision is asked for any of it.
func TestABareTokenKeepsItsGrantsScope(t *testing.T) {
	r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
	asked := &askedDecider{}
	r.proxy.decider = asked
	tokenValueGrant(r, 7001)
	client := r.client(workerPlaceholder)

	sent := len(r.service.Requests())
	if answer, body := r.do(client, http.MethodGet, "https://"+boundHost+"/repos/acme/a", "", "Authorization", "Bearer "+workerPlaceholder); answer.StatusCode == http.StatusForbidden {
		t.Fatalf("the read answered %d %q; want it carried", answer.StatusCode, body)
	}
	carried := r.service.Requests()[sent:]
	if len(carried) != 1 || carried[0].Header.Get("Authorization") != "Bearer "+githubAcmeToken {
		t.Fatalf("the read reached the service as %+v; want the one token its release named", carried)
	}
	// The proxy's own refusal of a revoke still answers, which is no decision of Cedar's.
	answer, _ := r.do(client, http.MethodDelete, "https://"+boundHost+"/installation/token", "", "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeTokenRevokeRefused {
		t.Fatalf("the revoke answered %d %s; want 403 %s, the proxy's own", answer.StatusCode, answer.Header.Get(codeHeader), codeTokenRevokeRefused)
	}
	if asked.count() != 0 {
		t.Fatalf("a bare-token release asked for %d decisions: %+v; its grant decides it", asked.count(), asked.last(t))
	}
}

// TestGrantOnlyFormsKeepTheirOwnChecks: the two forms that get no per-request decision are not
// thereby unchecked. The App's own JSON Web Token is held to GET and HEAD under /app, and a
// bare-token release is held by the proxy's own rules; each refusal reaches no service, and no
// decision is asked for either.
func TestGrantOnlyFormsKeepTheirOwnChecks(t *testing.T) {
	for _, row := range []struct {
		name, method, path string
		hold               func(*rig)
		code               string
	}{
		{"the App's token outside /app", http.MethodGet, "/repos/acme/a", appValueGrant, codeAppTokenRefused},
		{"the App's token by a method /app does not take", http.MethodPost, "/app", appValueGrant, codeAppTokenRefused},
		{"a bare token on GitHub's revoke", http.MethodDelete, "/installation/token", func(r *rig) { tokenValueGrant(r, 7001) }, codeTokenRevokeRefused},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRuledRig(t, githubRules(), Options{GitHubAPIHost: boundHost})
			asked := &askedDecider{}
			r.proxy.decider = asked
			row.hold(r)
			sent := len(r.service.Requests())
			answer, body := r.do(r.client(workerPlaceholder), row.method, "https://"+boundHost+row.path, "",
				"Authorization", "Bearer "+workerPlaceholder)
			reached := len(r.service.Requests()) - sent
			if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != row.code || reached != 0 {
				t.Fatalf("the request answered %d %s %q and reached the service %d times; want 403 %s and nothing carried",
					answer.StatusCode, answer.Header.Get(codeHeader), body, reached, row.code)
			}
			if asked.count() != 0 {
				t.Fatalf("a grant-only form asked for %d decisions; its grant and the proxy's rules hold it", asked.count())
			}
		})
	}
}
