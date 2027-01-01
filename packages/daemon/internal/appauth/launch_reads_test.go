package appauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type chainRig struct {
	t          *testing.T
	g          *fakeAppGitHub
	manager    *Manager
	reads      *LaunchReads
	said       *bytes.Buffer
	credential runtime.ControllerCredential
}

func newChainRig(t *testing.T) *chainRig {
	t.Helper()
	g, manager := newFakeAppGitHub(t)
	log, said := bundleLog()
	reads := NewLaunchReads(g.clock, log)
	return &chainRig{t: t, g: g, manager: manager, reads: reads, said: said,
		credential: reads.ControllerCredential(manager, servesOneOf(), ghrepo.Renames{}, NewInstalled(), nil, quietBundleLog())}
}

func boundCredential(g *fakeAppGitHub, manager *Manager) (launchChain, runtime.ControllerCredential) {
	reads := NewLaunchReads(g.clock, quietBundleLog())
	return reads, reads.ControllerCredential(manager, servesOneOf(), ghrepo.Renames{}, NewInstalled(), nil, quietBundleLog())
}

func (r *chainRig) try(owner string) error {
	_, err := r.credential(context.Background(), owner)
	return err
}

func (r *chainRig) answers(when string) {
	r.t.Helper()
	if err := r.try(""); err != nil {
		r.t.Fatalf("%s: the controller's credential = %v, want it minted", when, err)
	}
}

func (r *chainRig) parked(when string) *ParkedRead {
	r.t.Helper()
	before := r.g.requests().total
	err := r.try("")
	var parked *ParkedRead
	if !errors.As(err, &parked) {
		r.t.Fatalf("%s: the controller's credential = %v, want it parked", when, err)
	}
	if sent := r.g.requests().total - before; sent != 0 {
		r.t.Fatalf("%s: the parked credential sent %d GitHub requests, want none", when, sent)
	}
	return parked
}

func (r *chainRig) fails(when string) {
	r.t.Helper()
	before := r.g.requests().listings()
	if err := r.try(""); !gitHubFailed(err) {
		r.t.Fatalf("%s: the controller's credential = %v, want GitHub's failure", when, err)
	}
	if sent := r.g.requests().listings() - before; sent != 1 {
		r.t.Fatalf("%s: the credential sent %d listings, want 1", when, sent)
	}
}

func (r *chainRig) parkAfterSixFailures() {
	r.t.Helper()
	before := r.g.requests().listings()
	r.g.failWhile(func(time.Time) bool { return true })
	r.reads.Spawn()
	for send := range 6 {
		r.fails(fmt.Sprintf("send %d of the launch", send+1))
		r.g.advance(emulatedLaunchBackoff << send)
	}
	r.g.failWhile(func(time.Time) bool { return false })
	if listed := r.g.requests().listings() - before; listed != 6 {
		r.t.Fatalf("the chain listed the App's installations %d times before it parked, want 6: one send and five more", listed)
	}
	r.parked("the try after the sixth failed send")
}

func TestALaunchChainParksAFailedCredentialAfterFiveMoreSendsAndTriesItHourly(t *testing.T) {
	t.Parallel()
	r := newChainRig(t)
	r.parkAfterSixFailures()
	parkedAt := launchEvidenceStart.Add(emulatedLaunchBackoff * (1 + 2 + 4 + 8 + 16))

	first := r.parked("the launch's next try")
	if wait := LaunchFailure(first); !errors.As(wait, new(*runtime.CredentialWaits)) {
		t.Fatalf("LaunchFailure(parked) = %v, want a wait on GitHub", wait)
	}
	if want := parkedAt.Add(time.Hour).Sub(r.g.clock()); first.RetryAfter != want {
		t.Fatalf("the parked credential waits %s, want %s: until its hourly try", first.RetryAfter, want)
	}
	said := r.said.String()
	for _, want := range []string{"controller: a GitHub read of the controller's launch is parked", launchCredential,
		"GitHub App installation discovery failed (502)", "hourly try 1 of 24", "a new spawn request"} {
		if !strings.Contains(said, want) {
			t.Fatalf("the park was logged %q, want it to name %q", said, want)
		}
	}
	for _, relaunch := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute} {
		r.g.advance(relaunch)
		r.reads.Relaunch()
		r.parked("a relaunch inside the hour")
	}
	if reason := r.reads.Parked(); !strings.Contains(reason, "is parked") || !strings.Contains(reason, parkedAt.Add(time.Hour).Format(time.RFC3339)) {
		t.Fatalf("the parked reason = %q, want the parked credential and its hourly try at %s", reason, parkedAt.Add(time.Hour).Format(time.RFC3339))
	}
	r.g.advance(parkedAt.Add(time.Hour).Sub(r.g.clock()))
	before := r.g.requests().listings()
	r.answers("the hourly try, with no GitHub event")
	if listed := r.g.requests().listings() - before; listed != 1 {
		t.Fatalf("the hourly try listed %d times, want 1", listed)
	}
	if reason := r.reads.Parked(); reason != "" {
		t.Fatalf("the answered credential is still parked: %q", reason)
	}
}

func TestANewSpawnRequestTriesAParkedCredentialAtOnce(t *testing.T) {
	t.Parallel()
	r := newChainRig(t)
	r.parkAfterSixFailures()
	r.g.advance(time.Minute)
	r.parked("a retry with no request")

	r.reads.Spawn()
	r.answers("the new spawn request's try")
}

func TestAParkedCredentialPastItsHourlyTriesWaitsForARequestAtMostHourly(t *testing.T) {
	t.Parallel()
	for _, request := range []struct {
		name string
		ask  func(*LaunchReads)
	}{
		{name: "a relaunch", ask: (*LaunchReads).Relaunch},
		{name: "a spawn request", ask: (*LaunchReads).Spawn},
	} {
		t.Run(request.name, func(t *testing.T) {
			t.Parallel()
			r := newChainRig(t)
			r.parkAfterSixFailures()
			r.g.failWhile(func(time.Time) bool { return true })
			for try := range 24 {
				r.g.advance(30 * time.Minute)
				r.parked("a retry between hourly tries")
				r.g.advance(30 * time.Minute)
				r.fails(fmt.Sprintf("hourly try %d", try+1))
			}
			if listed := r.g.requests().listings(); listed != 30 {
				t.Fatalf("the chain listed %d times, want 30: six sends, then 24 hourly tries", listed)
			}
			r.g.failWhile(func(time.Time) bool { return false })
			for range 3 {
				r.g.advance(time.Hour)
				r.parked("an hour with no request, past the hourly tries")
			}
			r.g.advance(time.Minute)
			reason := r.reads.Parked()
			request.ask(r.reads)
			if !strings.Contains(reason, "the 24 hourly tries are spent") {
				t.Fatalf("the parked reason = %q, want it to say the hourly tries are spent", reason)
			}
			r.answers(request.name + " more than an hour after the last try")

			r.reads.Running()
			r.g.advance(time.Hour)
			r.parkAfterSixFailures()
			r.g.failWhile(func(time.Time) bool { return true })
			for range 24 {
				r.g.advance(time.Hour)
				r.fails("an hourly try")
			}
			r.g.failWhile(func(time.Time) bool { return false })
			r.g.advance(30 * time.Minute)
			request.ask(r.reads)
			r.parked(request.name + " half an hour after the last try")
			r.g.advance(30 * time.Minute)
			r.answers("the owed try, an hour after the last one")
		})
	}
}

func TestAParkedCredentialIsTriedOnceGitHubAnswersAnotherCallerForItsApp(t *testing.T) {
	t.Parallel()
	r := newChainRig(t)
	r.parkAfterSixFailures()
	r.g.advance(time.Minute)
	r.parked("a retry before GitHub answered anyone")

	if _, err := r.manager.ReadToken(context.Background(), Review, "acme"); err != nil {
		t.Fatalf("another caller's read token of the review App: %v", err)
	}
	r.g.advance(time.Second)
	r.answers("the try GitHub's answer to another caller woke")
}

func TestARelaunchAfterAFailureThatIsNotGitHubsReusesTheHeldListing(t *testing.T) {
	t.Parallel()
	ladder := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute}
	for _, tc := range []struct {
		name    string
		bound   bool
		listing int
	}{
		{name: "in a launch chain", bound: true, listing: 1},
		{name: "unbound, as main reads", listing: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newChainRig(t)
			if !tc.bound {
				_, r.credential = unboundCredential(r.g, r.manager)
			}
			r.reads.Spawn()
			r.answers("the first launch")
			first := r.g.requests()
			for _, wait := range ladder {
				r.g.advance(wait)
				r.reads.Relaunch()
				r.answers("a relaunch after the pod died")
			}
			got := r.g.requests()
			if got.listings() != tc.listing {
				t.Fatalf("the launches listed the App's installations %d times, want %d (%s)", got.listings(), tc.listing, got)
			}
			if tc.bound && got.total != first.total {
				t.Fatalf("the relaunches sent %d GitHub requests, want none: the listing and the lease are held (%s)", got.total-first.total, got)
			}
		})
	}
}

func TestARelaunchWhoseHeldListingLacksTheAskedOwnerReadsGitHub(t *testing.T) {
	t.Parallel()
	r := newChainRig(t)
	r.reads.Spawn()
	r.answers("the first launch")
	r.g.advance(10 * time.Minute)
	r.reads.Relaunch()

	if err := r.try("globex"); !errors.Is(err, ErrDefaultOwnerNotInstalled) {
		t.Fatalf("a relaunch asking for globex = %v, want ErrDefaultOwnerNotInstalled", err)
	}
	if listed := r.g.requests().listings(); listed != 2 {
		t.Fatalf("the launches listed %d times, want 2: the held listing lacks globex, so GitHub is asked", listed)
	}
}

func TestOutOfALaunchChainTheCredentialIsNotBounded(t *testing.T) {
	t.Parallel()
	r := newChainRig(t)
	r.g.failWhile(func(time.Time) bool { return true })
	for range 12 {
		r.fails("a credential refresh out of a chain")
		r.g.advance(time.Minute)
	}

	r.g.advance(time.Hour)
	r.parkAfterSixFailures()
	r.reads.Running()
	r.g.failWhile(func(time.Time) bool { return true })
	r.fails("a refresh once the controller runs")
}

func TestACredentialRefreshInALaunchChainReadsAsOutOfOne(t *testing.T) {
	t.Parallel()
	r := newChainRig(t)
	refresh := githubrate.WithCaller(context.Background(), runtime.CredentialRefreshCaller)
	r.g.failWhile(func(time.Time) bool { return true })
	r.reads.Spawn()
	for try := range 10 {
		if _, err := r.credential(refresh, ""); !gitHubFailed(err) {
			t.Fatalf("refresh %d in the chain = %v, want GitHub's failure", try+1, err)
		}
		r.g.advance(time.Minute)
	}
	if listed := r.g.requests().listings(); listed != 10 {
		t.Fatalf("ten refreshes in the chain listed %d times, want 10", listed)
	}
	r.parkAfterSixFailures()
	r.g.advance(time.Minute)

	if _, err := r.credential(refresh, ""); err != nil {
		t.Fatalf("a refresh while the launch's read is parked = %v, want it minted", err)
	}
	r.answers("the launch's try after GitHub answered the refresh")
}

type failingOwners struct {
	sends int
	err   error
}

func (f *failingOwners) InstalledOwners(context.Context, AppRole) ([]string, error) {
	f.sends++
	return nil, f.err
}

func (f *failingOwners) Token(context.Context, AppRole, string) (Lease, error) { return Lease{}, f.err }

func (f *failingOwners) ReadToken(context.Context, AppRole, string) (Lease, error) {
	return Lease{}, f.err
}

func TestALaunchChainCountsOnlyTheReadsGitHubDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{
		"a definite answer": &AnswerError{Err: errors.New("read the App's installations failed (404)"),
			Answer: &githubrest.Answer{Method: http.MethodGet, Path: "/app/installations", Status: http.StatusNotFound}},
		"a grant that waits on a person's approval": &TransientError{Err: approvalPending{err: errors.New("token_command failed (exit 75)")}},
		"a token command still running":             &TransientError{Err: fmt.Errorf("token_command is still running: %w", ErrCommandPending)},
		"a token command past its limit":            &TransientError{Err: &commandOutlived{err: fmt.Errorf("token_command did not finish: %w", context.DeadlineExceeded)}},
		"a failed token command":                    &commandFailed{err: errors.New("token_command failed (exit 1)")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := launchEvidenceStart
			source := &failingOwners{err: failure}
			reads := NewLaunchReads(func() time.Time { return now }, quietBundleLog())
			credential := reads.ControllerCredential(source, servesOneOf(), ghrepo.Renames{}, NewInstalled(), nil, quietBundleLog())
			try := func() error {
				_, err := credential(context.Background(), "")
				return err
			}
			reads.Spawn()
			for send := range 10 {
				if err := try(); errors.As(err, new(*ParkedRead)) {
					t.Fatalf("send %d of the launch = %v, want it sent", send+1, err)
				}
			}
			if source.sends != 10 {
				t.Fatalf("ten tries sent %d reads, want 10: a failure that is not GitHub's keeps the launch's ladder", source.sends)
			}

			source.err = &TransientError{Err: errors.New("GitHub App installation discovery failed (502)")}
			for range 6 {
				_ = try()
			}
			if err := try(); !errors.As(err, new(*ParkedRead)) {
				t.Fatalf("the try after six GitHub failures = %v, want it parked", err)
			}
			now = now.Add(time.Hour)
			source.err = failure
			_ = try()
			before := source.sends
			if err := try(); errors.As(err, new(*ParkedRead)) {
				t.Fatalf("the try after the hourly try failed for another cause = %v, want it sent", err)
			}
			if sent := source.sends - before; sent != 1 {
				t.Fatalf("the try after the hourly try failed for another cause sent %d reads, want 1", sent)
			}
		})
	}
}

func TestControllerLaunchesSendNoMoreGitHubRequestsInALaunchChainThanUnbound(t *testing.T) {
	t.Parallel()
	for _, scenario := range launchScenarios {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			unbound := measureLaunches(t, scenario, unboundCredential)
			bound := measureLaunches(t, scenario, boundCredential)
			if over := bound.exceeds(unbound); len(over) != 0 {
				t.Fatalf("the launch chain sends more than the unbound credential: %v (bound %s, unbound %s)", over, bound, unbound)
			}
			if bound.total >= unbound.total {
				t.Fatalf("the launch chain sends %s, want fewer than the unbound %s", bound, unbound)
			}
			planted := measureLaunches(t, scenario, plantedCredential)
			if over := planted.exceeds(unbound); len(over) == 0 {
				t.Fatalf("the comparison missed one planted request: planted %s, unbound %s", planted, unbound)
			}
		})
	}
}
