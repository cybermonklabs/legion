package policy_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type heldDirectory struct {
	*groupstest.Directory
	entered, release chan struct{}
	held             atomic.Bool
}

func (d *heldDirectory) Want(names []string) {
	if d.held.CompareAndSwap(false, true) {
		close(d.entered)
		<-d.release
	}
	d.Directory.Want(names)
}

// TestBlockedGroupDiscoveryDoesNotDelayEitherPublisher holds the first full load's group interest
// in Want. A reread's publication is live in Get while Want is held, and a full load publishes
// and returns. The reread itself answers only once the worker has written its own effect, which
// is queued after the held one. In a synctest bubble, synctest.Wait returns once every other
// goroutine is durably blocked, so the reread has published and is waiting, or has returned.
func TestBlockedGroupDiscoveryDoesNotDelayEitherPublisher(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &heldDirectory{Directory: groupstest.New(), entered: make(chan struct{}), release: make(chan struct{})}
		var release sync.Once
		open := func() { release.Do(func() { close(d.release) }) }
		t.Cleanup(open)
		store := memory.New(policytest.Secret("TEAM_KEY", approversOwner, policy.TierHuman, "v"))
		loader := policytest.Loader(store)
		loader.Groups = d
		cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		<-d.entered
		store.Put(policytest.Secret("TEAM_KEY", reviewersOwner, policy.TierHuman, "v"))
		reread := make(chan error, 1)
		go func() { _, err := cur.RefreshOne(t.Context(), "TEAM_KEY"); reread <- err }()
		synctest.Wait()
		if cur.Get().Secrets["TEAM_KEY"].Owner != reviewersOwner {
			t.Fatal("the reread's metadata was not published while Want is blocked")
		}
		select {
		case err := <-reread:
			t.Fatalf("RefreshOne answered %v while the effect queued before its own was held", err)
		default:
		}
		full := make(chan error, 1)
		go func() { full <- cur.Refresh(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-full:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("the full publication waited while Want is blocked")
		}
		open()
		if err := <-reread; err != nil {
			t.Fatal(err)
		}
		policytest.WaitEffects(t, cur)
		if got, want := d.Wants(), [][]string{{approversGroup}, {reviewersGroup}}; !slices.EqualFunc(got, want, slices.Equal) {
			t.Fatalf("ordered full-load interest = %v; want %v, with no reread discovery", got, want)
		}
		if cur.Get().Groups() != record.Groups(d) {
			t.Fatal("publication lost its directory")
		}
	})
}

type heldPolicyLog struct {
	mu               sync.Mutex
	messages         []string
	message          string
	entered, release chan struct{}
	held             atomic.Bool
}

func (l *heldPolicyLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *heldPolicyLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *heldPolicyLog) WithGroup(string) slog.Handler            { return l }
func (l *heldPolicyLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == l.message && l.held.CompareAndSwap(false, true) {
		close(l.entered)
		<-l.release
	}
	l.mu.Lock()
	l.messages = append(l.messages, r.Message)
	l.mu.Unlock()
	return nil
}

// A manual-refresh fixture owns its startup worker even though NewCurrent does not wait for it.
// Hold that worker's profiles-applied line across the owner's return: the next test must not
// start while it can still write into the process-global log capture.
func TestAManualPolicyFixtureFinishesItsStartupEffectsBeforeItsOwnerReturns(t *testing.T) {
	var returnedEarly atomic.Bool
	synctest.Test(t, func(t *testing.T) {
		log := &heldPolicyLog{message: policy.ProfilesAppliedMessage, entered: make(chan struct{}), release: make(chan struct{})}
		logtest.SetDefault(t, log)
		finished := make(chan struct{})
		t.Cleanup(func() { close(finished) }) // Runs after the fixture's own cleanup.
		var release sync.Once
		open := func() { release.Do(func() { close(log.release) }) }
		go func() {
			<-log.entered
			synctest.Wait()
			select {
			case <-finished:
				returnedEarly.Store(true)
			default:
			}
			open()
		}()
		heldCurrent(t)
		<-log.entered
	})
	if returnedEarly.Load() {
		t.Fatal("heldCurrent's owner finished cleanup while its startup profiles-applied effect was held; it can write into the next test's capture")
	}
}

// TestBlockedPolicyLogDoesNotDelayPublicationAndEffectsStayOrdered holds the full load's
// RefusedMessage line in the log sink. The full load returns, and the reread's publication is
// live in Get, while the line is held. The reread answers only once its own ServableMessage line,
// which the worker writes after the held one, is written. synctest.Wait proves each return or
// wait as in TestBlockedGroupDiscoveryDoesNotDelayEitherPublisher.
func TestBlockedPolicyLogDoesNotDelayPublicationAndEffectsStayOrdered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &heldPolicyLog{message: policy.RefusedMessage, entered: make(chan struct{}), release: make(chan struct{})}
		restore := logtest.Swap(t, log)
		defer restore()
		var release sync.Once
		open := func() { release.Do(func() { close(log.release) }) }
		defer open()
		store := memory.New(policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"))
		cur := policytest.Current(t, store)
		store.Put(policytest.Secret("APP_KEY", typeOwner, "invalid", "v"))
		full := make(chan error, 1)
		go func() { full <- cur.Refresh(t.Context()) }()
		<-log.entered
		synctest.Wait()
		select {
		case err := <-full:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("the full publication waited for its held log sink")
		}
		store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierHuman, "v"))
		reread := make(chan error, 1)
		go func() { _, err := cur.RefreshOne(t.Context(), "APP_KEY"); reread <- err }()
		synctest.Wait()
		if cur.Get().Secrets["APP_KEY"].Tier != policy.TierHuman {
			t.Fatal("blocked log hid the new policy")
		}
		select {
		case err := <-reread:
			t.Fatalf("RefreshOne answered %v before its own transition line was written", err)
		default:
		}
		open()
		if err := <-reread; err != nil {
			t.Fatal(err)
		}
		log.mu.Lock()
		defer log.mu.Unlock()
		if want := []string{policy.ProfilesAppliedMessage, policy.RefusedMessage, policy.ServableMessage}; !slices.Equal(log.messages, want) {
			t.Fatalf("lines written when RefreshOne answered = %v; want exactly %v", log.messages, want)
		}
	})
}

type effectAnswer struct {
	lookup policy.Lookup
	err    error
}

// The reread publishes metadata, then holds its value read. A later full load decodes the
// same value and reaches its own held Want. Neither the original reread nor a confirming
// reread may inherit that later publication's unfinished effects.
func TestARereadWaitsForItsOwnEffectsNotALaterPublication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &heldDirectory{Directory: groupstest.New(), entered: make(chan struct{}), release: make(chan struct{})}
		d.held.Store(true) // Let startup register; hold the later full publication.
		var release sync.Once
		open := func() { release.Do(func() { close(d.release) }) }
		t.Cleanup(open)
		valid := policytest.TypeValue(policy.TypeGoogleLogin)
		store := &capturedRead{Store: memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, valid))}
		loader := policytest.Loader(store)
		loader.Groups = d
		cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		policytest.WaitEffects(t, cur)
		store.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, valid+"\n"))
		value := store.hold(t, "value")
		done := make(chan effectAnswer, 1)
		go func() {
			lk, err := cur.RefreshOne(t.Context(), "APP_KEY")
			done <- effectAnswer{lk, err}
		}()
		<-value.entered
		policytest.WaitEffects(t, cur) // The reread's own metadata effect is written.
		d.held.Store(false)
		if err := cur.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		<-d.entered
		value.open()
		synctest.Wait()
		select {
		case got := <-done:
			if got.err != nil || !got.lookup.Served {
				t.Fatalf("reread after its own effects = %+v; want served", got)
			}
		default:
			t.Fatal("reread waited for a later publication's held group registration")
		}
		go func() {
			lk, err := cur.RefreshOne(t.Context(), "APP_KEY")
			done <- effectAnswer{lk, err}
		}()
		synctest.Wait()
		select {
		case got := <-done:
			if got.err != nil || !got.lookup.Served {
				t.Fatalf("confirming reread = %+v; want served", got)
			}
		default:
			t.Fatal("a confirming reread inherited an unrelated effect wait")
		}
		open()
		policytest.WaitEffects(t, cur)
	})
}

// Hold each kind of own effect, after its publication. The uncanceled reread must wait;
// cancellation ends only that wait, not its Lookup, Moved names or the worker's queued writes.
func TestARereadAwaitsItsMetadataValueAndFallbackEffectsUntilItsCallerEnds(t *testing.T) {
	valid := policytest.TypeValue(policy.TypeGoogleLogin)
	app := appSource()
	word := policytest.Secret("github.alice.read", alice, policy.TierAgent, "v")
	for _, row := range []struct {
		name, lookupName, file, message, reason, owner string
		before, after                                  memory.Secret
		extra                                          *memory.Secret
		served, failValue, failName                    bool
	}{
		{
			name: "metadata", lookupName: "APP_KEY", message: policy.RefusedMessage,
			before: policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"),
			after:  policytest.Secret("APP_KEY", typeOwner, "invalid", "v"),
			reason: policy.ReasonTierTagMalformed, owner: typeOwner,
		},
		{
			name: "value_refusal", lookupName: "APP_KEY", message: policy.RefusedMessage,
			before: typeSecret("APP_KEY", policy.TypeGoogleLogin, valid),
			after:  typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable),
			reason: policy.ReasonValueMalformed, owner: typeOwner,
		},
		{
			name: "value_read_failure", lookupName: "APP_KEY", message: policy.ValueReadFailedMessage,
			before: typeSecret("APP_KEY", policy.TypeGoogleLogin, valid),
			after:  typeSecret("APP_KEY", policy.TypeGoogleLogin, valid+"\n"),
			served: true, failValue: true, owner: typeOwner,
		},
		{
			name: "profile_source", lookupName: "GITHUB_READ", file: policytest.KindsFile(readProfile),
			before: app, after: withValue(app, undecodable), message: policy.RefusedMessage,
			reason: policy.ReasonProfileSourceMissing, owner: appOwner,
		},
		{
			name: "word_fallback", lookupName: "github.alice.read", message: policy.RefusedMessage,
			before: policytest.Secret("github.alice", alice, policy.TierAgent, "v"),
			after:  policytest.Secret("github.alice", alice, policy.TierHuman, "v"),
			extra:  &word, reason: policy.ReasonNameIsAccessWord, owner: alice,
		},
		{
			name: "source_then_absent", lookupName: "github.alice.read", message: policy.ServableMessage,
			before: policytest.Secret("github.alice", alice, "invalid", "v"),
			after:  policytest.Secret("github.alice", alice, policy.TierHuman, "v"),
			reason: policy.ReasonAbsent,
		},
		{
			name: "source_then_error", lookupName: "github.alice.read", message: policy.ServableMessage,
			before:   policytest.Secret("github.alice", alice, "invalid", "v"),
			after:    policytest.Secret("github.alice", alice, policy.TierHuman, "v"),
			failName: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, canceled := range []bool{false, true} {
				mode := "written"
				if canceled {
					mode = "canceled"
				}
				t.Run(mode, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						log := &heldPolicyLog{message: row.message, entered: make(chan struct{}), release: make(chan struct{})}
						logtest.SetDefault(t, log)
						var release sync.Once
						open := func() { release.Do(func() { close(log.release) }) }
						store := memory.New(row.before)
						var observed secretstore.Store = store
						if row.failName {
							observed = secretstoretest.Failing{Store: store, DescribeID: policytest.ID(row.lookupName), DescribeErr: errReadRefused}
						}
						file := row.file
						if file == "" {
							file = policytest.ProfilesFile()
						}
						cur := policytest.ProfiledCurrent(t, observed, file, daemonService)
						t.Cleanup(open)
						store.Put(row.after)
						if row.extra != nil {
							store.Put(*row.extra)
						}
						if row.failValue {
							store.FailNext("read", errReadRefused)
						}
						ctx, cancel := context.WithCancel(t.Context())
						defer cancel()
						done := make(chan effectAnswer, 1)
						go func() {
							lk, err := cur.RefreshOne(ctx, row.lookupName)
							done <- effectAnswer{lk, err}
						}()
						<-log.entered
						synctest.Wait()
						_, served := cur.Get().Secrets[row.lookupName]
						if served != row.served {
							t.Fatalf("Get served=%t while the own effect is held; want %t", served, row.served)
						}
						select {
						case got := <-done:
							t.Fatalf("reread answered %+v before its own effect was written", got)
						default:
						}
						if canceled {
							cancel()
						} else {
							open()
						}
						synctest.Wait()
						select {
						case got := <-done:
							owner := got.lookup.Owner
							if got.lookup.Served {
								owner = got.lookup.Secret.Owner
							}
							rightError := got.err == nil
							if row.failName {
								rightError = errors.Is(got.err, policy.ErrWordNameUnread) && errors.Is(got.err, errReadRefused) &&
									!errors.Is(got.err, policy.ErrValueUnchecked)
							}
							if !rightError || got.lookup.Served != row.served || got.lookup.Reason != row.reason || owner != row.owner ||
								!slices.Contains(got.lookup.Moved, row.lookupName) {
								t.Fatalf("reread answer = %+v; want served=%t reason=%q owner=%q and the reread name in Moved", got, row.served, row.reason, row.owner)
							}
						default:
							t.Fatal("reread kept waiting after its own effect was written or its caller ended")
						}
						if canceled {
							open()
							policytest.WaitEffects(t, cur)
						}
						log.mu.Lock()
						written := slices.Contains(log.messages, row.message)
						log.mu.Unlock()
						if !written {
							t.Fatalf("worker did not write %q", row.message)
						}
					})
				})
			}
		})
	}
}

func TestPolicyEffectsRestartAfterIdleAndOutliveTheTickerContext(t *testing.T) {
	d := groupstest.New()
	store := memory.New()
	loader := policytest.Loader(store)
	loader.Groups = d
	ctx, cancel := context.WithCancel(t.Context())
	cur, err := policy.NewCurrent(ctx, loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	policytest.WaitEffects(t, cur)
	cancel()
	for range 40 {
		store.Put(policytest.Secret("TEAM_KEY", approversOwner, policy.TierHuman, "v"))
		if err := cur.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		policytest.WaitEffects(t, cur)
		store.Delete(policytest.ID("TEAM_KEY"))
		if err := cur.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		policytest.WaitEffects(t, cur)
	}
	got := d.Wants()
	if len(got) != 81 {
		t.Fatalf("drained %d full-load effects; want exactly 81", len(got))
	}
	for i, names := range got {
		want := []string(nil)
		if i%2 == 1 {
			want = []string{approversGroup}
		}
		if !slices.Equal(names, want) {
			t.Fatalf("generation %d interest = %v; want %v", i+1, names, want)
		}
	}
}
