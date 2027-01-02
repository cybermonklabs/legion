package appops_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// headInMemory is a policy.Revisions with no database: one committed head.
type headInMemory struct {
	mu   sync.Mutex
	head policyrev.Head
	// unread is what a read of the head's identity fails with, nil for one that succeeds.
	unread error
	// reading runs once, after the next read of the head's identity and before its answer.
	reading func()
}

func (h *headInMemory) PolicyHead(context.Context) (policyrev.Head, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.head, nil
}

func (h *headInMemory) PolicyIdentity(context.Context) (policyrev.Head, error) {
	h.mu.Lock()
	head, reading, err := h.head, h.reading, h.unread
	h.reading = nil
	h.mu.Unlock()
	if err != nil {
		return policyrev.Head{}, err
	}
	if reading != nil {
		reading()
	}
	head.Snapshot = nil
	return head, nil
}

func (h *headInMemory) PolicyIdentityBeside(ctx context.Context) (policyrev.Head, error) {
	return h.PolicyIdentity(ctx)
}

// CommitPolicyRevision makes candidate the next revision, validated: the served policy's first
// load, and an activation, are the only commits of these tests.
func (h *headInMemory) CommitPolicyRevision(_ context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	revision := h.head.Revision + 1
	h.head = policyrev.Head{Revision: revision, SnapshotDigest: candidate.SnapshotDigest, Snapshot: candidate.Snapshot,
		ProfileGeneration: candidate.ProfileGeneration, ProfileFileDigest: candidate.ProfileFileDigest,
		ConfigurationDigest: candidate.ConfigurationDigest, DescriptorVersion: candidate.DescriptorVersion,
		ValidatedRevision: revision, ValidatedAt: candidate.Started}
	return h.head, nil
}

// githubInMemory answers every request 200 and counts them.
type githubInMemory struct{ requests atomic.Int64 }

func (g *githubInMemory) RoundTrip(request *http.Request) (*http.Response, error) {
	g.requests.Add(1)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: request}, nil
}

// The caller bound to the App that only profile generation 1 serves, and the one bound to the App
// that only generation 2 serves, so whose operation is made tells which generation decided it.
const (
	callerOfFirst  = "first"
	callerOfSecond = "second"
)

// operationRig is an Executor whose process serves profile generation 1 and has loaded generation
// 2 of the same secrets, each from a secret store of its own, with the head, the stores and GitHub
// in memory.
type operationRig struct {
	executor  *appops.Executor
	revisions *headInMemory
	stores    map[int64]*memory.Store
	loaded    map[int64]int
	github    *githubInMemory
	first     policy.Loader
	second    policy.Loader
	candidate policyrev.Candidate
}

// newOperationRig is the rig whose process holds generation 2 prepared where holds is true, and
// otherwise holds nothing prepared.
func newOperationRig(t *testing.T, holds bool) *operationRig {
	t.Helper()
	app := func(name string) memory.Secret {
		return policytest.TypeSecret(name, policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	}
	r := &operationRig{revisions: &headInMemory{}, stores: map[int64]*memory.Store{}, loaded: map[int64]int{}, github: &githubInMemory{}}
	loader := func(generation int64, serves string) policy.Loader {
		r.stores[generation] = memory.New(app("FIRST_APP"), app("SECOND_APP"))
		loader := policytest.Loader(r.stores[generation])
		loader.Revisions = r.revisions
		loader.Configuration.StoreProvider, loader.Configuration.SourcePrefix = memory.Name, "memory:"+policytest.Prefix
		loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[%s]}`, generation, policytest.AppProfile(serves)))
		return loader
	}
	r.first, r.second = loader(1, "FIRST_APP"), loader(2, "SECOND_APP")
	serving, err := policy.NewCurrentOn(t.Context(), r.first, 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	next, err := policy.NewCandidateOn(t.Context(), r.second, nil)
	if err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	candidate, _, held := next.PreparedCandidate()
	if !held {
		t.Fatal("the candidate's load prepared nothing")
	}
	r.candidate = candidate
	for generation, store := range r.stores {
		r.loaded[generation] = store.Calls("")
	}
	if holds {
		serving.HoldCandidate(t.Context(), next, nil)
	}
	r.executor = &appops.Executor{Policy: serving, GitHub: secrets.GitHubApp{HTTP: &http.Client{Transport: r.github}},
		Bindings: map[string]appops.Binding{
			callerOfFirst:  {Source: "FIRST_APP", AppID: "123456"},
			callerOfSecond: {Source: "SECOND_APP", AppID: "123456"},
		}}
	return r
}

// called is how often generation's secret store has been called since the two policies loaded.
func (r *operationRig) called(generation int64) int {
	return r.stores[generation].Calls("") - r.loaded[generation]
}

// activate commits generation 2 as another process's activation does.
func (r *operationRig) activate(t *testing.T) {
	t.Helper()
	if _, err := r.revisions.CommitPolicyRevision(t.Context(), r.candidate); err != nil {
		t.Fatalf("activate generation 2: %v", err)
	}
}

// selectDuringRead has another operation of the process publish the prepared policy while the next
// operation reads the head, after that operation captured the live set.
func (r *operationRig) selectDuringRead(t *testing.T) {
	t.Helper()
	head, err := r.revisions.PolicyIdentity(t.Context())
	if err != nil {
		t.Fatalf("read the head: %v", err)
	}
	r.revisions.reading = func() {
		if selected, err := r.executor.Policy.SelectPrepared(t.Context(), head); err != nil || !selected {
			t.Errorf("another operation's SelectPrepared = %t, %v; want the prepared policy published", selected, err)
		}
	}
}

// revise commits a later revision of generation 1, whose FIRST_APP names no account its profile
// asks for, as another pod does after its owner narrows the App.
func (r *operationRig) revise(t *testing.T) {
	t.Helper()
	peer, err := policy.NewCurrentOn(t.Context(), r.first, 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the other pod's policy: %v", err)
	}
	app, _ := r.stores[1].Get(policytest.ID("FIRST_APP"))
	app.Tags[policy.TagGitHubOwners] = "elsewhere"
	r.stores[1].Put(app)
	if err := peer.Refresh(t.Context()); err != nil {
		t.Fatalf("the other pod's load: %v", err)
	}
	if _, served := peer.Get().Secrets["FIRST_APP"]; served {
		t.Fatal("the later revision still serves FIRST_APP; want it narrowed out of its profile")
	}
}

// do makes caller's getApp operation.
func (r *operationRig) do(t *testing.T, caller string) (appops.Answer, error) {
	t.Helper()
	return r.doIn(t.Context(), t, caller)
}

func (r *operationRig) doIn(ctx context.Context, t *testing.T, caller string) (appops.Answer, error) {
	t.Helper()
	call, err := appops.CallOf(wire.AppOperationRequest{Operation: wire.AppOperationGetApp})
	if err != nil {
		t.Fatalf("the getApp call: %v", err)
	}
	return r.executor.Do(ctx, caller, call)
}

// TestAnAppOperationDecidesUnderTheCommittedGeneration: the operation is made as the App the
// committed head's generation serves, and refused for the one only the other generation serves:
// where the live set is at the head, where the head is ahead and the process holds it prepared,
// and where another operation publishes that prepared policy after this one captured the old set.
// The App's value is the one thing read of the secret store of the generation that decided, and
// nothing is read of the other generation's.
// If this test fails because it is brittle, delete it.
func TestAnAppOperationDecidesUnderTheCommittedGeneration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		moves            func(*testing.T, *operationRig)
		generation       int64
		served, unserved string
	}{
		{"the live set is at the head", func(*testing.T, *operationRig) {}, 1, callerOfFirst, callerOfSecond},
		{"the head is ahead and prepared", func(t *testing.T, r *operationRig) { r.activate(t) }, 2, callerOfSecond, callerOfFirst},
		{"another operation publishes the prepared policy first", func(t *testing.T, r *operationRig) {
			r.activate(t)
			r.selectDuringRead(t)
		}, 2, callerOfSecond, callerOfFirst},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOperationRig(t, true)
			row.moves(t, r)
			answer, err := r.do(t, row.served)
			if err != nil || answer.Status != http.StatusOK {
				t.Fatalf("the operation of the App the head serves = %+v, %v; want GitHub's 200", answer, err)
			}
			if got := r.executor.Policy.Get().Head.ProfileGeneration; got != row.generation {
				t.Fatalf("the process publishes generation %d; want %d", got, row.generation)
			}
			if _, err := r.do(t, row.unserved); !errors.Is(err, appops.ErrSourceUnserved) {
				t.Fatalf("the operation of the App the head does not serve answered %v; want ErrSourceUnserved", err)
			}
			for generation := range r.stores {
				want := 0
				if generation == row.generation {
					want = 1
				}
				if got := r.called(generation); got != want {
					t.Fatalf("the operations called generation %d's secret store %d times; want %d", generation, got, want)
				}
			}
			if sent := r.github.requests.Load(); sent != 1 {
				t.Fatalf("the operations sent GitHub %d requests; want one", sent)
			}
		})
	}
}

// TestAnAppOperationThatCannotReachTheHeadDoesNothing: where the head is ahead and the process
// holds nothing prepared, and where the head cannot be read, the operation answers
// policy.ErrPolicyStale, naming which, with nothing read of the secret store and nothing sent to
// GitHub, and the process goes on publishing the generation it had.
// If this test fails because it is brittle, delete it.
func TestAnAppOperationThatCannotReachTheHeadDoesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		holds bool
		moves func(*testing.T, *operationRig)
		says  string
	}{
		{"the head is ahead and nothing is prepared", false, func(t *testing.T, r *operationRig) { r.activate(t) }, "cannot reach"},
		{"the head cannot be read", true, func(_ *testing.T, r *operationRig) {
			r.revisions.unread = errors.New("the database is unavailable")
		}, "the committed policy head could not be read: the database is unavailable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOperationRig(t, row.holds)
			row.moves(t, r)
			for _, caller := range []string{callerOfFirst, callerOfSecond} {
				if _, err := r.do(t, caller); !errors.Is(err, policy.ErrPolicyStale) || !strings.Contains(err.Error(), row.says) {
					t.Fatalf("the %s caller's operation answered %v; want policy.ErrPolicyStale saying %q", caller, err, row.says)
				}
			}
			if first, second, sent := r.called(1), r.called(2), r.github.requests.Load(); first != 0 || second != 0 || sent != 0 {
				t.Fatalf("the operations called generation 1's secret store %d times, generation 2's %d times and GitHub %d times; want none", first, second, sent)
			}
			if got := r.executor.Policy.Get().Head.ProfileGeneration; got != 1 {
				t.Fatalf("the process publishes generation %d; want the 1 it served", got)
			}
		})
	}
}

// TestAnAppNarrowedAtALaterRevisionIsNotSigned: another pod committed the revision that narrows the
// App, and this one has not reread it. Its operation takes one catch-up load and is refused under
// that revision; where the operation's budget is already spent it is refused with no load. Neither
// sends GitHub anything.
//
// Control: hold the operation to the head's generation alone, and it is made as the narrowed App.
func TestAnAppNarrowedAtALaterRevisionIsNotSigned(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		spent bool
		want  error
		lists int
	}{
		{"the budget unspent", false, appops.ErrSourceUnserved, 1},
		{"the budget spent", true, policy.ErrPolicyStale, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOperationRig(t, false)
			ctx := policy.OneCatchUp(t.Context())
			if row.spent {
				if err := r.executor.Policy.CatchUp(ctx); err != nil {
					t.Fatalf("spend the catch-up budget at the head: %v", err)
				}
			}
			r.revise(t)
			lists := r.stores[1].Calls("list")
			if answer, err := r.doIn(ctx, t, callerOfFirst); !errors.Is(err, row.want) {
				t.Fatalf("the narrowed App's operation = %+v, %v; want %v", answer, err, row.want)
			}
			if listed := r.stores[1].Calls("list") - lists; listed != row.lists {
				t.Errorf("the operation listed the store %d times; want %d", listed, row.lists)
			}
			if sent := r.github.requests.Load(); sent != 0 {
				t.Errorf("the operation sent GitHub %d requests; want none", sent)
			}
		})
	}
}

// TestAnAppOperationHasACatchUpOfItsOwnUnderAnActivatedPolicy: the operation's catch-up load is
// spent when generation 2 activates, and once the operation has read that head another pod commits
// an owner's change over it. The check before the request leaves finds the head moved, and the
// operation takes a load under the new policy and is made, once.
//
// Control: keep one budget for the whole operation, and it is refused with nothing sent.
func TestAnAppOperationHasACatchUpOfItsOwnUnderAnActivatedPolicy(t *testing.T) {
	t.Parallel()
	r := newOperationRig(t, true)
	var got atomic.Int64
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		got.Add(1)
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(github.Close)
	r.executor.GitHub = secrets.GitHubApp{Base: github.URL, HTTP: github.Client()}
	ctx := policy.OneCatchUp(t.Context())
	if err := r.executor.Policy.CatchUp(ctx); err != nil {
		t.Fatalf("spend the catch-up budget at the head: %v", err)
	}
	r.activate(t)
	lists := r.stores[2].Calls("list")
	r.revisions.reading = func() {
		r.stores[2].Put(policytest.Secret("OWNERS_KEY", policy.OwnerShared, policy.TierAgent, "v"))
		if _, err := policy.NewCurrentOn(t.Context(), r.second, 24*time.Hour, nil); err != nil {
			t.Errorf("the other pod's load: %v", err)
		}
	}
	answer, err := r.doIn(ctx, t, callerOfSecond)
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("the operation = %+v, %v; want GitHub's answer", answer, err)
	}
	if sent := got.Load(); sent != 1 {
		t.Errorf("GitHub got %d requests; want one", sent)
	}
	if listed := r.stores[2].Calls("list") - lists; listed != 2 {
		t.Errorf("the store was listed %d times; want the other pod's load and the operation's own", listed)
	}
}

// TestAnActivationNeverSendsAnAppOperationUnderTheOldPolicy: over net/http's own transport, an
// operation that an activation overtakes once it was decided, and before its request leaves, sends
// GitHub nothing and is decided again, here refused. One whose request GitHub already has when the
// activation lands is answered GitHub's answer and is not sent twice.
//
// Control: leave AppRequest.Check unset, and the first sends GitHub one request.
func TestAnActivationNeverSendsAnAppOperationUnderTheOldPolicy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		afterSent bool
		want      error
		sent      int64
	}{
		{"before the request leaves", false, appops.ErrSourceUnserved, 0},
		{"after GitHub has the request", true, nil, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOperationRig(t, true)
			activate := func() {
				if _, err := r.revisions.CommitPolicyRevision(context.WithoutCancel(t.Context()), r.candidate); err != nil {
					t.Errorf("activate generation 2: %v", err)
				}
			}
			var got atomic.Int64
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if got.Add(1) == 1 && row.afterSent {
					activate()
				}
				_, _ = io.WriteString(w, "{}")
			}))
			t.Cleanup(github.Close)
			r.executor.GitHub = secrets.GitHubApp{Base: github.URL, HTTP: github.Client()}
			if !row.afterSent {
				// The activation lands after the read of the head the operation is decided by.
				r.revisions.reading = activate
			}
			answer, err := r.do(t, callerOfFirst)
			if !errors.Is(err, row.want) || row.want == nil && answer.Status != http.StatusOK {
				t.Fatalf("the overtaken operation = %+v, %v; want %v", answer, err, row.want)
			}
			if got := got.Load(); got != row.sent {
				t.Fatalf("GitHub got %d requests; want %d", got, row.sent)
			}
		})
	}
}
